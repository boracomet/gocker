package service

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

// system is a service manager that remembers what it was told.
type system struct {
	ran    []string
	answer map[string]string // a command and what it prints; "!" in front makes it fail
}

func (s *system) run(command string, args ...string) (string, error) {
	line := strings.Join(append([]string{command}, args...), " ")
	s.ran = append(s.ran, line)
	out, bad := strings.CutPrefix(s.answer[line], "!")
	if bad {
		return out, &exec.ExitError{}
	}
	return out, nil
}

func TestBootOn(t *testing.T) {
	for _, c := range []struct {
		name, platform string
		own            bool
		command, says  string
		want           bool
	}{
		{"a Mac that was never asked", "darwin-launchd", true, "launchctl print-disabled user/501", "disabled services = {\n\t\"com.docker.helper\" => disabled\n}", true},
		{"a Mac, off", "darwin-launchd", true, "launchctl print-disabled user/501", "\t\"gocker\" => disabled\n", false},
		{"an older Mac, off", "darwin-launchd", false, "launchctl print-disabled system", "\t\"gocker\" => true\n", false},
		{"a Mac, on again", "darwin-launchd", true, "launchctl print-disabled user/501", "\t\"gocker\" => enabled\n", true},
		{"another name that begins the same", "darwin-launchd", true, "launchctl print-disabled user/501", "\t\"gocker.old\" => disabled\n", true},
		{"systemd, on", "linux-systemd", false, "systemctl is-enabled gocker.service", "enabled\n", true},
		{"systemd, off", "linux-systemd", false, "systemctl is-enabled gocker.service", "!disabled\n", false},
		{"systemd of one person, off", "linux-systemd", true, "systemctl --user is-enabled gocker.service", "!disabled\n", false},
		{"procd, off", "linux-procd", false, "/etc/init.d/gocker enabled", "!", false},
		{"procd, on", "linux-procd", false, "/etc/init.d/gocker enabled", "", true},
	} {
		s := &system{answer: map[string]string{c.command: c.says}}
		on, err := Boot{Platform: c.platform, Own: c.own, UID: 501, run: s.run}.On()
		if err != nil || on != c.want || !slices.Equal(s.ran, []string{c.command}) {
			t.Errorf("%s: %v, %v after %q", c.name, on, err, s.ran)
		}
	}
	s := &system{answer: map[string]string{"systemctl is-enabled gocker.service": "!Failed to connect to bus"}}
	if _, err := (Boot{Platform: "linux-systemd", run: s.run}).On(); err == nil {
		t.Error("an answer that nobody understands counts as one")
	}
}

func TestBootSet(t *testing.T) {
	for _, c := range []struct {
		platform string
		own      bool
		on, off  string
	}{
		{"darwin-launchd", true, "launchctl enable user/501/gocker", "launchctl disable user/501/gocker"},
		{"darwin-launchd", false, "launchctl enable system/gocker", "launchctl disable system/gocker"},
		{"linux-systemd", false, "systemctl enable gocker.service", "systemctl disable gocker.service"},
		{"linux-systemd", true, "systemctl --user enable gocker.service", "systemctl --user disable gocker.service"},
		{"linux-procd", false, "/etc/init.d/gocker enable", "/etc/init.d/gocker disable"},
	} {
		s := &system{}
		b := Boot{Platform: c.platform, Own: c.own, UID: 501, run: s.run}
		if err := errors.Join(b.Set(true), b.Set(false)); err != nil || !slices.Equal(s.ran, []string{c.on, c.off}) {
			t.Errorf("%s: %v after %q", c.platform, err, s.ran)
		}
	}
	if b := (Boot{Platform: "linux-rcs"}); b.Set(true) != nil || !errors.Is(b.Set(false), ErrManual) {
		t.Error("a system without the choice must say so")
	}
}

// launchd does not start what is switched off, so it is switched on for that moment.
func TestAwake(t *testing.T) {
	const ask = "launchctl print-disabled user/501"
	s := &system{answer: map[string]string{ask: `"gocker" => disabled`}}
	b := Boot{Platform: "darwin-launchd", Own: true, UID: 501, run: s.run}
	failed := errors.New("no")
	if err := b.Awake(func() error { s.ran = append(s.ran, "start"); return failed }); !errors.Is(err, failed) {
		t.Fatal(err)
	}
	if want := []string{ask, "launchctl enable user/501/gocker", "start", "launchctl disable user/501/gocker"}; !slices.Equal(s.ran, want) {
		t.Fatalf("%q", s.ran)
	}
	s.ran, s.answer = nil, nil
	if err := b.Awake(func() error { return nil }); err != nil || !slices.Equal(s.ran, []string{ask}) {
		t.Fatalf("%v after %q", err, s.ran)
	}
}

func TestBootOnFreeBSD(t *testing.T) {
	s := &system{answer: map[string]string{"service gocker enabled": "!"}}
	b := Boot{Platform: "freebsd", Script: Unit{Exe: "/usr/local/bin/gocker"}.FreeBSD(), root: t.TempDir(), run: s.run}
	file := filepath.Join(b.root, rcdFile)
	if err := errors.Join(os.MkdirAll(filepath.Dir(file), 0o755), os.WriteFile(file, []byte("#!/bin/sh\nname=\"gocker\"\n"), 0o755)); err != nil {
		t.Fatal(err)
	}
	if on, err := b.On(); !on || err != nil || len(s.ran) > 0 {
		t.Fatalf("the script of an older Gocker always starts: %v %v %q", on, err, s.ran)
	}
	if err := b.Set(false); err != nil || !slices.Equal(s.ran, []string{"service gocker disable"}) {
		t.Fatalf("%v after %q", err, s.ran)
	}
	if raw, _ := os.ReadFile(file); string(raw) != b.Script {
		t.Fatalf("the older script is still there: %s", raw)
	}
	if on, err := b.On(); on || err != nil {
		t.Fatal(on, err)
	}
	s.ran = nil
	if done, err := b.ByHand("start"); !done || err != nil || !slices.Equal(s.ran, []string{"service gocker onestart"}) {
		t.Fatalf("%v %v after %q", done, err, s.ran)
	}
}

// daemon(8) stays behind with the output of the command that started it.
func TestByHandDoesNotWaitForTheService(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a shell script")
	}
	bin := t.TempDir()
	script := "#!/bin/sh\n[ \"$2\" = onestart ] || { echo \"no $2\" >&2; exit 3; }\nsleep 20 &\necho $! > \"$0.pid\"\n"
	if err := os.WriteFile(filepath.Join(bin, "service"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	defer func() {
		if pid, err := os.ReadFile(filepath.Join(bin, "service.pid")); err == nil {
			_ = exec.Command("kill", strings.TrimSpace(string(pid))).Run()
		}
	}()
	begin := time.Now()
	if done, err := (Boot{Platform: "freebsd"}).ByHand("start"); !done || err != nil {
		t.Fatal(done, err)
	}
	if d := time.Since(begin); d > 10*time.Second {
		t.Fatalf("it waited %v for the service to end", d)
	}
	if _, err := (Boot{Platform: "freebsd"}).ByHand("stop"); err == nil || !strings.Contains(err.Error(), "no onestop") {
		t.Fatalf("the reason is missing: %v", err)
	}
}

func TestBootOfOldSystems(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("links")
	}
	b := Boot{Platform: "unix-systemv", root: t.TempDir()}
	for _, l := range []string{"rc2.d", "rc3.d", "runlevels/default"} {
		if err := os.MkdirAll(filepath.Join(b.root, "etc", l), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, want := range []bool{true, true, false, false, true} {
		if err := b.Set(want); err != nil {
			t.Fatal(err)
		}
		if on, err := b.On(); on != want || err != nil {
			t.Fatalf("%v, want %v: %v", on, want, err)
		}
	}
	b.Platform = "linux-openrc"
	if on, err := b.On(); on || err != nil {
		t.Fatal(on, err)
	}
	if err := os.Symlink("/etc/init.d/gocker", filepath.Join(b.root, "etc/runlevels/default/gocker")); err != nil {
		t.Fatal(err)
	}
	if on, err := b.On(); !on || err != nil {
		t.Fatal(on, err)
	}
	s := &system{}
	b.run = s.run
	if err := errors.Join(b.Set(false), b.Set(true)); err != nil || !slices.Equal(s.ran, []string{"rc-update del gocker default", "rc-update add gocker default"}) {
		t.Fatalf("%v after %q", err, s.ran)
	}
}

func TestPlaces(t *testing.T) {
	dir := t.TempDir()
	if !Passing(filepath.Join(dir, "gocker")) {
		t.Errorf("%s does not last", dir)
	}
	home := filepath.Join(string(filepath.Separator), "home", "ada")
	for path, want := range map[string]bool{
		filepath.Join(home, "Downloads", "gocker"):       true,
		filepath.Join(home, "Desktop", "a", "gocker"):    true,
		filepath.Join(home, "Downloads2", "gocker"):      false,
		filepath.Join(home, ".local", "bin", "gocker"):   false,
		filepath.Join(home, "..Downloads", "x"):          false,
		filepath.Join(home, "projects", "tmp", "gocker"): false,
	} {
		if got := Untidy(path, home, false); got != want {
			t.Errorf("%s: %v", path, got)
		}
		if !Untidy(path, home, true) {
			t.Errorf("%s: a service of the whole machine must not run from somebody's home", path)
		}
		if Passing(path) {
			t.Errorf("%s lasts", path)
		}
	}
}

func TestProgramOfTheMachine(t *testing.T) {
	place := ProgramPlace(filepath.Join(t.TempDir(), "ada"), true)
	if runtime.GOOS != "windows" && Untidy(place, "/", true) { // a service often has / as its home
		t.Errorf("%s is the right place", place)
	}
}

func TestMove(t *testing.T) {
	root := t.TempDir()
	from, to := filepath.Join(root, "a"), filepath.Join(root, "new", "b")
	if err := errors.Join(os.Mkdir(from, 0o700), os.WriteFile(filepath.Join(from, "x"), []byte("1"), 0o600)); err != nil {
		t.Fatal(err)
	}
	back, err := Move(from, to)
	if err != nil {
		t.Fatal(err)
	}
	if raw, err := os.ReadFile(filepath.Join(to, "x")); string(raw) != "1" || err != nil {
		t.Fatalf("%q %v", raw, err)
	}
	if err := back(); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(to, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := Move(from, to); !errors.Is(err, os.ErrExist) {
		t.Fatalf("it moved over something else: %v", err)
	}
	if _, err := os.Stat(filepath.Join(from, "x")); err != nil {
		t.Fatal(err)
	}
}
