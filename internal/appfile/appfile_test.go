package appfile

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/boracomet/gocker/internal/core"
)

// A dozen lines of aliases stand for gigabytes. Whoever may push code may not fill the memory of the panel with them.
func TestParseDoesNotGrow(t *testing.T) {
	text := "domains: &x0 [a, a, a, a, a, a, a, a]\n"
	for i := range 9 {
		text += fmt.Sprintf("x%d: &x%d [%s*x%d]\n", i+1, i+1, strings.Repeat(fmt.Sprintf("*x%d, ", i), 7), i)
	}
	var told *core.Error
	if _, err := Parse(text); !errors.As(err, &told) || !strings.Contains(told.Message.EN, "repeats") {
		t.Errorf("%v", err)
	}
}

func TestParse(t *testing.T) {
	f, err := Parse("# how it runs\nbuild: npm run build\nstart: node server.js\nport: 3000\nhealth: /up\nenv:\n  VERSION: 1.10\n  DEBUG: false\n  EMPTY:\n  TEXT: \"a: b\"\n  NUMBER: -007\n  LONG: |\n    one\n    two\n  TAG: !!str 5\nvolumes:\n  data: /app/data\n")
	if err != nil {
		t.Fatal(err)
	}
	if want := map[string]Value{"VERSION": "1.10", "DEBUG": "false", "EMPTY": "", "TEXT": "a: b", "NUMBER": "-007", "LONG": "one\ntwo\n", "TAG": "5"}; !maps.Equal(f.Env, want) {
		t.Errorf("env: %v", f.Env)
	}
	own := core.App{Driver: core.DriverDocker, BuildCmd: "old", BeforeCmd: "migrate", MemoryMB: 256, Port: 8080, Web: true}
	mine := []core.Volume{{Name: "files", Path: "/files"}}
	a := own
	vols, err := f.Apply(&a, mine)
	if err != nil {
		t.Fatal(err)
	}
	if a.BuildCmd != "npm run build" || a.RunCmd != "node server.js" || a.BeforeCmd != "migrate" || a.Port != 3000 || !a.Web || a.HealthPath != "/up" || a.MemoryMB != 256 {
		t.Errorf("%+v", a)
	}
	if !slices.Equal(vols, []core.Volume{{Name: "data", Path: "/app/data"}}) || mine[0].Name != "files" {
		t.Errorf("storage %v, mine %v", vols, mine)
	}
	if got := a.FromFile.Names(); !slices.Equal(got, []string{"buildCmd", "env", "healthPath", "port", "runCmd", "volumes"}) {
		t.Errorf("names: %v", got)
	}
	again := a
	if v, err := f.Apply(&again, vols); err != nil || again != a || !slices.Equal(v, vols) {
		t.Errorf("twice is not the same as once: %+v %v %v", again, v, err)
	}
	// The next version decides only the way it is built. What people chose in the panel is back.
	next, err := Parse("dockerfile: ops/Dockerfile")
	if err != nil {
		t.Fatal(err)
	}
	vols, err = next.Apply(&a, vols)
	if want := own; err != nil || a.Port != want.Port || a.BuildCmd != want.BuildCmd || a.RunCmd != "" || a.HealthPath != "" || a.BuildMethod != core.BuildDockerfile || a.Dockerfile != "ops/Dockerfile" || !slices.Equal(vols, mine) {
		t.Errorf("%+v %v %v", a, vols, err)
	}
	if vols, err = (File{}).Apply(&a, vols); err != nil || a != own || !slices.Equal(vols, mine) {
		t.Errorf("without a file: %+v %v %v", a, vols, err)
	}
	a = core.App{Driver: core.DriverProcess, BuildMethod: core.BuildCommand}
	if _, err := next.Apply(&a, nil); err != nil || a.BuildMethod != core.BuildCommand || a.FromFile != "" {
		t.Errorf("a Dockerfile without containers: %+v %v", a, err)
	}
	env := f.WithEnv([]core.EnvVar{{Key: "DEBUG", Value: "true", Secret: true}})
	if len(env) != len(f.Env) || env[0].Value != "true" || !env[0].Secret {
		t.Errorf("env: %v", env)
	}
	for _, bad := range []string{"prot: 3000", "port: many", "- a\n- b", "env: x", "env: {A: [1]}", "port: 1\nweb: yes", "start: [a]", "memory: 1", "port: [1", "\tport: 1"} {
		_, err := Parse(bad)
		if e, ok := err.(*core.Error); !ok || e.Code != "bad_app_file" || strings.Contains(e.Message.EN, "\n") {
			t.Errorf("%q: %v", bad, err)
		} else {
			t.Log(e.Message.EN)
		}
	}
	for _, empty := range []string{"", "# nothing yet\n"} {
		if f, err := Parse(empty); err != nil || len(f.says("")) != 0 {
			t.Errorf("%v %v", f, err)
		}
	}
}

func TestRead(t *testing.T) {
	dir, outside := t.TempDir(), filepath.Join(t.TempDir(), "secret")
	write := func(name, text string) {
		if err := os.WriteFile(name, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if text, err := Read(dir, ""); text != "" || err != nil {
		t.Errorf("%q %v", text, err)
	}
	if err := os.Mkdir(filepath.Join(dir, "web"), 0o755); err != nil {
		t.Fatal(err)
	}
	write(filepath.Join(dir, "web", "gocker.yml"), "port: 1")
	write(outside, "port: 2")
	if text, err := Read(dir, "web"); text != "port: 1" || err != nil {
		t.Errorf("%q %v", text, err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "gocker.yaml")); err != nil {
		t.Skip(err)
	}
	if text, err := Read(dir, ""); text != "" || err == nil {
		t.Errorf("followed a link out of the code: %q", text)
	}
	_ = os.Remove(filepath.Join(dir, "gocker.yaml"))
	write(filepath.Join(dir, "gocker.yaml"), strings.Repeat("#", maxSize+1))
	if _, err := Read(dir, ""); err == nil {
		t.Error("read a file that is too large")
	}
}

func TestWrite(t *testing.T) {
	a := core.App{BuildMethod: core.BuildDockerfile, Dockerfile: "ops/Dockerfile", RunCmd: `sh -c "a: b # c"`, Port: 3000, Web: true, HealthPath: "/up", Watch: "libs/a,libs/b"}
	env := []core.EnvVar{{Key: "KEY", Value: "hush", Secret: true}, {Key: "TEAM", Value: "x", Shared: "TEAM"}}
	for i, v := range []string{"", "1.10", "007", "true", "null", "~", "a: b", "# no remark", " spaces ", "one\ntwo\n", "one\n\n  two", "\"quoted\"", "'", "*star", "&and", "%x", "@at", "`tick`", "{a: 1}", "[1]", "- a", "?", "0x1F", "1e3", ".inf", "2026-01-01", "yes", "ğüşı 🙂", "a\tb", "<a\tb>&\u2028", "a\n\tb\r\n", `c:\dir`, "<<", "=", "!tag", "|", ">"} {
		env = append(env, core.EnvVar{Key: "V" + string(rune('A'+i%26)) + string(rune('a'+i/26)), Value: v})
	}
	vols := []core.Volume{{Name: "data", Path: "/app/data"}, {Name: "x-1", Path: "/x y"}}
	text, hidden, err := Write(a, env, vols)
	if err != nil || strings.Contains(text, "hush") || !slices.Equal(hidden, []string{"KEY", "TEAM"}) {
		t.Fatalf("%v %v\n%s", hidden, err, text)
	}
	f, err := Parse(text)
	if err != nil {
		t.Fatalf("%v\n%s", err, text)
	}
	b := core.App{Driver: core.DriverDocker, Web: true}
	got, err := f.Apply(&b, nil)
	b.Driver, b.FromFile = "", ""
	if err != nil || a != b || !slices.Equal(got, vols) {
		t.Errorf("%+v %v %v\n%s", b, got, err, text)
	}
	for _, v := range env[2:] {
		if string(f.Env[v.Key]) != v.Value {
			t.Errorf("%q became %q", v.Value, f.Env[v.Key])
		}
	}
	if text, _, err := Write(core.App{Web: true}, nil, nil); err != nil || strings.TrimSpace(text) != "{}" {
		t.Errorf("nothing to say: %q %v", text, err)
	}
}

// The example people copy has to work, and to show everything there is.
func TestExampleInTheDocument(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "docs", "APP-FILE.md"))
	if err != nil {
		t.Fatal(err)
	}
	_, text, _ := strings.Cut(strings.ReplaceAll(string(raw), "\r\n", "\n"), "```yaml\n")
	text, _, _ = strings.Cut(text, "```")
	f, err := Parse(text)
	if err != nil {
		t.Fatal(err)
	}
	if n := len(f.says(core.DriverDocker)); n != len(strings.Split(words, ", "))+1 { // the Dockerfile counts twice
		t.Errorf("the example shows %d of the settings: %v", n, f.says(core.DriverDocker))
	}
	if f.Env["VERSION"] != "1.10" || f.Volumes["data"] != "/app/data" || *f.Build != "npm ci && npm run build" {
		t.Errorf("%+v", f)
	}
}
