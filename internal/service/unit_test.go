package service

import (
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

const awkward = `/srv/my data/100% "É" \ 'x' $HOME {{.}} {{{` + "`id`"

func TestSystemd(t *testing.T) {
	u := Unit{Description: "Gocker panel", Exe: "/opt/my apps/50%/gocker", Env: map[string]string{"GOCKER_ADDR": "127.0.0.1:9000", "GOCKER_DATA": awkward}}
	want := `[Unit]
Description=Gocker panel
ConditionFileIsExecutable=/opt/my apps/50%%/gocker

[Service]
StartLimitInterval=5
StartLimitBurst=10
ExecStart="/opt/my apps/50%%/gocker" serve
LimitNOFILE=65536
Restart=always
RestartSec=2
KillMode=mixed
EnvironmentFile=-/etc/sysconfig/gocker
Environment="GOCKER_ADDR=127.0.0.1:9000"
Environment="GOCKER_DATA=/srv/my data/100%% \"É\" \\ 'x' $HOME \x7b\x7b.}} \x7b\x7b\x7b` + "`id`" + `"

[Install]
WantedBy=multi-user.target
`
	if got := u.Systemd(); got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
	if got := systemdQuote("a\nExecStart=/bin/evil"); got != `"a\x0aExecStart=/bin/evil"` {
		t.Errorf("a line end starts a new line in the unit: %s", got)
	}

	// The systemd of one person only starts default.target.
	u.Own = true
	if got := u.Systemd(); !strings.HasSuffix(got, "\nWantedBy=default.target\n") || strings.Contains(got, "multi-user") {
		t.Errorf("own service:\n%s", got)
	}
}

// The script runs in a real shell, with stand-ins for rc.subr and daemon(8) that show what arrives.
func TestFreeBSD(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil || runtime.GOOS == "windows" {
		t.Skip("no shell")
	}
	u := Unit{Exe: "/opt/it's {{here}}/gocker", Env: map[string]string{"GOCKER_DATA": awkward, "GOCKER_ADDR": "127.0.0.1:9000"}}
	script := u.FreeBSD()
	if strings.Contains(script, "{{") {
		t.Errorf("the library would take this for a field of its template:\n%s", script)
	}
	for _, line := range []string{"#!/bin/sh\n", "\n# PROVIDE: gocker\n", "\n. /etc/rc.subr\n", "\ncommand=\"/usr/sbin/daemon\"\n", "\ngocker_env=\"IS_DAEMON=1\"\n", "\nrcvar=\"gocker_enable\"\n", "\nrun_rc_command \"$1\"\n"} {
		if !strings.Contains(script, line) {
			t.Errorf("%q is missing:\n%s", line, script)
		}
	}
	script = strings.Replace(script, ". /etc/rc.subr", `show() { for a in "$@"; do printf '[%s]\n' "$a"; done; }
load_rc_config() { [ "$1" = gocker ] && gocker_env=from-rc.conf; }
run_rc_command() { [ "$rcvar $gocker_enable $gocker_env" = "gocker_enable YES IS_DAEMON=1" ] || echo "$rcvar $gocker_enable $gocker_env"; eval "show $1 $command_args"; show "$GOCKER_DATA" "$GOCKER_ADDR" "$(sh -c 'printf %s "$PATH"')"; }`, 1)
	out, err := exec.Command(sh, "-c", script, "gocker", "start").CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	want := []string{"start", "-P", "/var/run/gocker.pid", "-r", "-t", "gocker: daemon", "-m", "2", "-o", "/var/log/gocker.log", u.Exe, "serve",
		awkward, "127.0.0.1:9000", "/sbin:/bin:/usr/sbin:/usr/bin:/usr/local/sbin:/usr/local/bin"}
	if got := strings.TrimSpace(string(out)); got != "["+strings.Join(want, "]\n[")+"]" {
		t.Errorf("got:\n%s", got)
	}
}

func TestShellQuote(t *testing.T) {
	for in, want := range map[string]string{
		"127.0.0.1:7878": "127.0.0.1:7878", // as before, so scripts stay easy to read
		"":               "''",
		"/srv/my data":   "'/srv/my data'",
		"a'b":            `'a'\''b'`,
		"~":              "'~'",
	} {
		if got := ShellQuote(in); got != want {
			t.Errorf("%q: got %s, want %s", in, got, want)
		}
	}
	if sh, err := exec.LookPath("sh"); err == nil && runtime.GOOS != "windows" {
		out, err := exec.Command(sh, "-c", "export X="+ShellQuote(awkward)+"; printf %s \"$X\"").Output()
		if err != nil || string(out) != awkward {
			t.Errorf("got %q, %v", out, err)
		}
	}
}

func TestWhereLog(t *testing.T) {
	for _, c := range []struct {
		platform string
		own      bool
		want     string
	}{
		{"linux-systemd", false, "journalctl -u gocker"},
		{"linux-systemd", true, "journalctl --user -u gocker"},
		{"linux-openrc", false, "/var/log/gocker.err"},
		{"darwin-launchd", true, filepath.Join("home", "gocker.err.log")},
		{"darwin-launchd", false, "/var/log/gocker.err.log"},
		{"windows-service", false, filepath.Join("data", "logs", "gocker.log")},
		{"freebsd", false, filepath.Join("data", "logs", "gocker.log")},
		{"linux-upstart", false, ""},
	} {
		if got := WhereLog(c.platform, c.own, "home", "data"); got != c.want {
			t.Errorf("%s, own %v: %q", c.platform, c.own, got)
		}
	}
}
