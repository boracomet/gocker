package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/kardianos/service"

	"github.com/boracomet/gocker/internal/config"
)

// Somebody downloads Gocker, opens it in a terminal, and lets it start with the computer from the panel. It becomes a
// service of this machine, so this belongs on a machine that nobody needs:
// GOCKER_SERVICE_TEST=1 go test -run TestRealStartup ./cmd/gocker
func TestRealStartup(t *testing.T) {
	if os.Getenv("GOCKER_SERVICE_TEST") != "1" {
		t.Skip("set GOCKER_SERVICE_TEST=1")
	}
	if serviceThere() || serviceForAll() {
		t.Fatal("a Gocker is already installed here")
	}
	home, err := config.HomeDataDir()
	if err != nil {
		t.Fatal(err)
	}
	dir, exe := t.TempDir(), "gocker"
	data := filepath.Join(dir, "data")
	if runtime.GOOS == "windows" { // the data does not move there
		exe, data = "gocker.exe", filepath.Join(home, "startup-test")
		t.Cleanup(func() { _ = os.RemoveAll(data) })
	} else if _, err := os.Stat(home); err == nil {
		t.Fatalf("%s is already there", home)
	}
	exe = filepath.Join(dir, exe)
	if out, err := exec.Command("go", "build", "-o", exe, ".").CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	addr, web := freeAddr(t), freeAddr(t)
	for k, v := range map[string]string{"GOCKER_ADDR": addr, "GOCKER_HTTP": web, "GOCKER_HTTPS": "off", "GOCKER_DB": "", "GOCKER_SECRET": "", "DOCKER_HOST": "unix:///nonexistent/docker.sock"} {
		t.Setenv(k, v)
	}
	run := func(program string, args ...string) string {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		c := exec.CommandContext(ctx, program, args...)
		if program == exe {
			c.Env = append(os.Environ(), "GOCKER_DATA="+data)
		}
		out, err := c.CombinedOutput()
		if err != nil {
			t.Fatalf("gocker %s: %v\n%s", strings.Join(args, " "), err, out)
		}
		return string(out)
	}
	log, err := os.Create(filepath.Join(dir, "log"))
	if err != nil {
		t.Fatal(err)
	}
	defer log.Close()
	defer func() {
		if t.Failed() {
			b, _ := os.ReadFile(log.Name())
			t.Logf("the panel in the terminal:\n%s", b)
		}
	}()
	open := func() (panel *exec.Cmd, ended chan error) {
		t.Helper()
		panel, ended = exec.Command(exe, "serve"), make(chan error, 1)
		panel.Env, panel.Stdout, panel.Stderr = append(os.Environ(), "GOCKER_DATA="+data), log, log
		if err := panel.Start(); err != nil {
			t.Fatal(err)
		}
		go func() { ended <- panel.Wait() }()
		return panel, ended
	}
	panel, ended := open()
	defer func() { _ = panel.Process.Kill() }()
	b := newBrowser(t, addr)
	answers := func() bool {
		res, err := b.c.Get("http://" + addr + "/healthz")
		if err == nil {
			res.Body.Close()
		}
		return err == nil && res.StatusCode == 200
	}
	eventually(t, "the panel to answer", 30*time.Second, answers)
	code := regexp.MustCompile(`token=(\S+)`).FindStringSubmatch(run(exe, "setup-token"))
	if code == nil {
		t.Fatal("no setup code")
	}
	b.call("POST", "/setup", m{"token": code[1], "name": "Ada", "email": "ada@example.com", "password": e2ePassword, "locale": "en"}, nil, 200)

	type state struct {
		Possible, Service, On, Ask, Settling bool
		Program, Data, Command, Start        string
		Why, Problem                         struct{ EN string }
	}
	var v state
	b.call("GET", "/startup", nil, &v, 200)
	t.Logf("before: %+v", v)
	if !v.Possible || !v.Ask || v.On || v.Service || v.Program == "" || (v.Data == "") != (runtime.GOOS == "windows") {
		t.Fatalf("a panel in a terminal, in a temporary folder: %+v", v)
	}
	if _, err := os.Stat(v.Program); err == nil {
		t.Fatalf("%s is already there", v.Program)
	}
	program, lasting := v.Program, v.Data
	if lasting == "" {
		lasting = data
	}

	if runtime.GOOS != "linux" && !ownService() {
		b.call("PUT", "/startup", m{"on": true}, &v, 200)
		eventually(t, "the panel to report that relocation was refused", 30*time.Second, func() bool {
			res, err := b.c.Get(b.base + "/startup")
			if err != nil {
				return false
			}
			defer res.Body.Close()
			return res.StatusCode == 200 && json.NewDecoder(res.Body).Decode(&v) == nil &&
				strings.Contains(v.Problem.EN, "cannot verify the running executable")
		})
		if serviceThere() || exists(program) || !exists(filepath.Join(data, config.DatabaseFile)) {
			t.Fatal("refusing relocation must leave the program and data in place and not install a service")
		}
		return
	}

	if service.Platform() == "linux-systemd" { // a service that cannot start: everything goes back to where it was
		units := "/etc/systemd/system"
		if ownService() {
			conf, err := os.UserConfigDir()
			if err != nil {
				t.Fatal(err)
			}
			units = filepath.Join(conf, "systemd/user")
		}
		broken := filepath.Join(units, "gocker.service.d", "broken.conf")
		if err := errors.Join(os.MkdirAll(filepath.Dir(broken), 0o755), os.WriteFile(broken, []byte("[Service]\nExecStartPre=/bin/false\n"), 0o644)); err != nil {
			t.Fatal(err)
		}
		mend := func() { _ = os.RemoveAll(filepath.Dir(broken)) }
		defer mend()
		b.call("PUT", "/startup", m{"on": true}, &v, 200)
		eventually(t, "the panel to end", 20*time.Second, func() bool { return !answers() })
		eventually(t, "the panel to come back in the terminal", settleLimit+stopLimit, answers)
		b.call("GET", "/startup", nil, &v, 200)
		t.Logf("after a service that cannot start: %+v", v)
		if v.Service || v.On || v.Problem.EN == "" || !v.Possible || v.Data != lasting || serviceThere() {
			t.Fatalf("%+v", v)
		}
		for path, want := range map[string]bool{filepath.Join(data, config.DatabaseFile): true, lasting: false, program: false} {
			if _, err := os.Stat(path); (err == nil) != want {
				t.Errorf("%s: there %v, want %v", path, err == nil, want)
			}
		}
		mend()
	}

	b.call("PUT", "/startup", m{"on": true}, &v, 200)
	if !v.Settling {
		t.Fatalf("%+v", v)
	}
	defer func() {
		if serviceThere() {
			_ = exec.Command(program, "service", "uninstall").Run()
		}
		_ = os.Remove(program)
	}()
	select {
	case err := <-ended:
		if err != nil {
			t.Fatalf("the panel in the terminal: %v", err)
		}
	case <-time.After(2 * time.Minute):
		t.Fatal("the panel in the terminal does not end")
	}
	if !answers() {
		t.Fatal("the terminal was given back before the service answers")
	}
	b.call("GET", "/startup", nil, &v, 200) // the same person is still signed in
	t.Logf("after: %+v", v)
	if !v.Service || !v.On || v.Ask || v.Program != "" || v.Data != "" || !v.Possible {
		t.Fatalf("as a service: %+v", v)
	}
	for path, want := range map[string]bool{filepath.Join(lasting, config.DatabaseFile): true, program: true, program + ".before": false, program + ".new": false, filepath.Join(dir, "data"): false} {
		if _, err := os.Stat(path); (err == nil) != want {
			t.Errorf("%s: there %v, want %v", path, err == nil, want)
		}
	}

	status := func() string { t.Helper(); return run(program, "service", "status") }
	if s := status(); !strings.Contains(s, "running") || !strings.Contains(s, "gocker service disable") {
		t.Errorf("status: %s", s)
	}
	b.call("PUT", "/startup", m{"on": false}, &v, 200)
	if v.On || !v.Service || !answers() || !strings.Contains(v.Start, "service start") {
		t.Fatalf("off means off after the next start, not now: %+v", v)
	}
	if s := status(); !strings.Contains(s, "running") || !strings.Contains(s, "gocker service enable") {
		t.Errorf("status: %s", s)
	}
	run(program, "service", "stop")
	eventually(t, "the service to stop", 30*time.Second, func() bool { return !answers() })
	run(program, "service", "start") // also when it does not start with the machine
	eventually(t, "the service to start", 30*time.Second, answers)
	b.call("GET", "/startup", nil, &v, 200)
	if v.On || !v.Service || v.Ask {
		t.Fatalf("starting it by hand changed the setting: %+v", v)
	}
	run(program, "service", "enable")
	b.call("GET", "/startup", nil, &v, 200)
	if !v.On {
		t.Fatalf("%+v", v)
	}
	run(program, "service", "disable")
	t.Setenv("GOCKER_ALLOW_PRIVATE_GIT", "1")
	run(program, "service", "install") // again: it takes the new setting and keeps the answer from before
	b.call("GET", "/startup", nil, &v, 200)
	settings := lasting
	if runtime.GOOS == "windows" { // the data stayed where it was, the settings belong to the machine
		settings = config.SystemDataDir()
	}
	kept, err := os.ReadFile(filepath.Join(settings, config.ServiceFile))
	if v.On || !v.Service || !strings.Contains(string(kept), "GOCKER_ALLOW_PRIVATE_GIT=1") {
		t.Fatalf("a changed setting: %+v %q %v", v, kept, err)
	}
	run(program, "service", "uninstall")
	eventually(t, "the service to be gone", 30*time.Second, func() bool { return !answers() && !serviceThere() })
	if _, err := os.Stat(filepath.Join(lasting, config.DatabaseFile)); err != nil {
		t.Errorf("the data must stay: %v", err)
	}
	if runtime.GOOS != "windows" {
		_ = os.RemoveAll(lasting)
	}
}
