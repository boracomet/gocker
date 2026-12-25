package security

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

// said is what a badly kept Ubuntu answers to root.
const said = `kernel Linux
uid 0
home /root
has apt-get
has systemctl
has docker
file /etc/os-release
	ID=ubuntu

glob /etc/apt/apt.conf.d/*
file /etc/apt/apt.conf.d/20auto-upgrades
	APT::Periodic::Unattended-Upgrade "1";

file /etc/ssh/sshd_config
	Include /etc/ssh/sshd_config.d/*.conf
	PermitRootLogin yes
	kernel Darwin

glob /etc/ssh/sshd_config.d/*.conf
glob /var/lib/apt/lists
time 1699990000 /var/lib/apt/lists
glob /usr/bin/unattended-upgrade
time 1600000000 /usr/bin/unattended-upgrade
ran 3 systemctl is-active gocker-keys
	inactive

ran 0 nft list ruleset

ran 0 iptables -S
	-P INPUT ACCEPT

ran 0 ss -H -tlnp
	LISTEN 0 128 0.0.0.0:22 0.0.0.0:* users:(("sshd",pid=1,fd=3))
	LISTEN 0 128 127.0.0.53%lo:53 0.0.0.0:* users:(("systemd-resolve",pid=2,fd=3))
	LISTEN 0 511 [::]:5432 [::]:* users:(("postgres",pid=9,fd=6))

cloud
ran 0 apt-get -s -o Debug::NoLocking=true --with-new-pkgs upgrade
	Inst openssl [3.0] (3.1 Ubuntu)
	Inst curl [8] (9 Ubuntu)

end
`

func found(items []Check) map[string]string {
	out := map[string]string{}
	for _, c := range items {
		out[c.ID] = c.Status
	}
	return out
}

func TestAnotherServer(t *testing.T) {
	check := func(said string, want map[string]string) {
		t.Helper()
		e, ended := farEnv(said, testNow)
		if !ended {
			t.Fatal("the end was not seen")
		}
		got := found(runChecks(t.Context(), e, farChecks()))
		for id, w := range want {
			if g := got[id]; g != w {
				t.Errorf("%s: %q, want %q", id, g, w)
			}
		}
	}
	check(said, map[string]string{"network.ssh-password": "bad", "network.ssh-root": "bad", "network.ports": "bad", "network.cloud-keys": "warn", "machine.updates": "warn", "machine.autoupdates": "ok"})
	good := strings.NewReplacer("PermitRootLogin yes", "PasswordAuthentication no\n\tKbdInteractiveAuthentication no", "[::]:5432", "[::1]:5432", "\tinactive", "\tactive",
		"\tInst openssl [3.0] (3.1 Ubuntu)\n\tInst curl [8] (9 Ubuntu)\n", "", `"1"`, `"0"`).Replace(said)
	check(good, map[string]string{"network.ssh-password": "ok", "network.ssh-root": "ok", "network.ports": "ok", "network.cloud-keys": "ok", "machine.updates": "ok", "machine.autoupdates": "warn"})

	if got := describe(listener{"*", 9000, "a\x1b[2Jb"}); got != "9000 (a[2Jb)" {
		t.Errorf("a program writes into the terminal of the reader: %q", got)
	}

	// What could not be read, or was not asked for, is not known.
	check(strings.Replace(said, "glob /etc/ssh/sshd_config.d/*.conf", "glob /etc/ssh/sshd_config.d/*.conf\nlocked /etc/ssh/sshd_config.d/50-cloud.conf", 1), map[string]string{"network.ssh-password": "unknown"})
	check(strings.Replace(said, "glob /etc/ssh/sshd_config.d/*.conf\n", "", 1), map[string]string{"network.ssh-password": "unknown"})
	check(strings.Replace(said, "ran 0 ss -H", "ran 1 ss -H", 1), map[string]string{"network.ports": "unknown"})
	check(strings.Replace(said, "ran 0 apt-get", "ran 124 apt-get", 1), map[string]string{"machine.updates": "unknown"})
	check(strings.Replace(said, "cloud\n", "", 1), map[string]string{"network.cloud-keys": ""})
}

// programs puts small programs into a folder that a shell looks into first.
func programs(t *testing.T, all map[string]string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("needs a shell of Unix")
	}
	dir := t.TempDir()
	for name, text := range all {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+text+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return "PATH=" + dir + ":/usr/bin:/bin"
}

// The script really runs in a shell here; only the programs that would ask this machine are others.
func TestGather(t *testing.T) {
	quiet := map[string]string{"dnf": "", "zypper": "", "apk": "", "pacman": "", "wget": "", "docker": "", "id": "echo 0", "uname": "echo Linux",
		"apt-get": `[ "$*" = "-s -o Debug::NoLocking=true --with-new-pkgs upgrade" ] && echo "Inst openssl"; printf 'end'`,
		"ss":      `echo 'LISTEN 0 1 *:6379 *:* users:(("redis-server",pid=1,fd=3))'; echo 'LISTEN 0 1 *:22 *:*'`, "curl": "exit 0",
		"systemctl": `[ "$2" = gocker-keys ] && echo active || { echo inactive; exit 3; }`, "nft": "", "iptables": "echo '-P INPUT ACCEPT'"}
	shell := "sh"
	if p, err := exec.LookPath("dash"); err == nil { // what sh is on Debian and Ubuntu, and stricter than others
		shell = p
	}
	ssh := t.TempDir()
	for name, text := range map[string]string{"sshd_config": "Include " + ssh + "/sshd_config.d/*.conf\nPasswordAuthentication yes\n",
		"sshd_config.d/50-cloud.conf": "PasswordAuthentication no\nKbdInteractiveAuthentication no\n"} {
		_ = os.MkdirAll(filepath.Join(ssh, "sshd_config.d"), 0o755)
		if err := os.WriteFile(filepath.Join(ssh, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	c := exec.Command(shell, "-s")
	c.Env = []string{programs(t, quiet), "HOME=" + t.TempDir()}
	c.Stdin = strings.NewReader("main() {\n" + strings.ReplaceAll(gather, "/etc/ssh", ssh) + "\n}\nmain </dev/null\n") // as internal/servers gives it
	out, err := c.Output()
	if err != nil {
		t.Fatal(err)
	}
	e, ended := farEnv(strings.ReplaceAll(string(out), ssh, "/etc/ssh"), testNow)
	if !ended || e.goos != "linux" || !e.admin {
		t.Fatalf("%s", out)
	}
	list, err := e.listeners(t.Context())
	if err != nil || len(list) != 2 || list[0] != (listener{"*", 6379, "redis-server"}) {
		t.Errorf("%v %v", list, err)
	}
	if up, code, err := e.run(t.Context(), "apt-get", "-s", "-o", "Debug::NoLocking=true", "--with-new-pkgs", "upgrade"); up != "Inst openssl\nend\n" || code != 0 || err != nil {
		t.Errorf("%q %d %v", up, code, err)
	}
	if got := found(runChecks(t.Context(), e, farChecks())); got["network.cloud-keys"] != "ok" || got["network.ports"] != "bad" || got["network.ssh-password"] != "ok" {
		t.Errorf("%v", got)
	}
}

func TestServersInTheReport(t *testing.T) {
	s := newService(t)
	s.checks = nil
	var runs atomic.Int32
	var fails error
	near := Far{ID: "srv_1", Name: "Berlin", Run: func(_ context.Context, script string, out io.Writer) error {
		runs.Add(1)
		if script != gather {
			t.Error("another script")
		}
		_, _ = io.WriteString(out, said)
		return fails
	}}
	list := []Far{near, {ID: "srv_2", Name: "Away"}}
	s.o.Servers = func() []Far { return list }
	at := testNow
	s.now = func() time.Time { return at }
	p := &core.Principal{Caps: []core.Cap{core.CapAll}}
	look := func(again bool) report {
		t.Helper()
		r, err := s.report(t.Context(), p, again)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	r := look(false)
	if len(r.Servers) != 2 || r.Servers[0].CheckedAt == 0 || r.Servers[1].CheckedAt != 0 || r.Servers[1].Why.In("en") == "" {
		t.Fatalf("%+v", r.Servers)
	}
	n := 0
	for _, c := range r.Items {
		if c.Group == "srv_1" && strings.HasSuffix(c.ID, "@srv_1") {
			n++
		}
	}
	if n != 6 || r.Score == 100 {
		t.Errorf("%d findings, score %d", n, r.Score)
	}
	at = at.Add(farFor / 2)
	look(false)
	if runs.Load() != 1 {
		t.Errorf("asked %d times", runs.Load())
	}
	at = at.Add(time.Second)
	if look(true); runs.Load() != 2 {
		t.Errorf("a person wants to know it now, asked %d times", runs.Load())
	}
	for id, want := range map[string]bool{"network.ports@srv_1": true, "network.ports@srv_9": false, "network.firewall@srv_1": false, "x@srv_1": false} {
		if s.known(id) != want {
			t.Errorf("%s: %t", id, !want)
		}
	}
	// It breaks off in the middle: nothing is said about it, instead of half of it.
	at, fails = at.Add(2*farFor), errors.New("gone")
	if r = look(false); r.Servers[0].CheckedAt != 0 || r.Servers[0].Why.In("en") == "" || len(r.Servers[0].items) != 0 {
		t.Errorf("%+v", r.Servers[0])
	}
	list = list[1:]
	if r = look(false); len(r.Servers) != 1 {
		t.Errorf("%+v", r.Servers)
	}
}

func TestCloudKeys(t *testing.T) {
	f := fake{goos: "linux", programs: []string{"docker", "systemctl"}, cloud: true}
	if c := cloudKeys(t.Context(), f.env()); status(c) != "warn" || len(c.Commands) != 1 || c.Link == "" {
		t.Errorf("%+v", c)
	}
	f.kept = true
	if c := cloudKeys(t.Context(), f.env()); status(c) != "ok" {
		t.Errorf("%+v", c)
	}
	f.cloud, f.kept = false, false
	if c := cloudKeys(t.Context(), f.env()); c != nil {
		t.Errorf("%+v", c)
	}
}

func TestKeysScript(t *testing.T) {
	if strings.Contains(KeysScript, "'") {
		t.Error("it stands between such quotes")
	}
	dir := t.TempDir()
	c := exec.Command("sh", "-c", strings.ReplaceAll(KeysScript, "/etc/systemd/system", dir))
	c.Env = []string{programs(t, map[string]string{"systemctl": `echo "$*" >> ` + dir + "/asked"})}
	if out, err := c.CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	unit, _ := os.ReadFile(filepath.Join(dir, "gocker-keys.service"))
	asked, _ := os.ReadFile(filepath.Join(dir, "asked"))
	want := "\nExecStart=iptables -w -t raw -I PREROUTING ! -i lo -d 169.254.0.0/16,100.100.100.200,168.63.129.16 -p tcp ! --dport 53 -m addrtype ! --dst-type LOCAL -j DROP\n[Install]\n"
	if !strings.HasPrefix(string(unit), "[Unit]\n") || !strings.Contains(string(unit), want) || string(asked) != "daemon-reload\nenable --now gocker-keys\n" {
		t.Errorf("%s\n%s", unit, asked)
	}
}
