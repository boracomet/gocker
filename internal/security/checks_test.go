package security

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestSSHServerThatIsOff(t *testing.T) {
	ctx := context.Background()
	config := map[string]string{"/etc/ssh/sshd_config": "PasswordAuthentication yes\n", "/etc/rc.conf": "sshd_enable=NO\n"}
	loaded := map[string]string{"launchctl print system/com.openssh.sshd": ""}
	for name, c := range map[string]struct {
		f    fake
		want string
	}{
		"mac off":          {fake{goos: "darwin", output: loaded, codes: map[string]int{"launchctl print system/com.openssh.sshd": 113}}, "none"},
		"mac on":           {fake{goos: "darwin", output: loaded}, "bad"},
		"mac cannot tell":  {fake{goos: "darwin"}, "bad"},
		"freebsd off":      {fake{goos: "freebsd"}, "none"},
		"linux off":        {fake{goos: "linux", programs: []string{"systemctl"}}, "none"},
		"linux by service": {fake{goos: "linux", programs: []string{"systemctl"}, output: map[string]string{"systemctl is-active sshd": "active\n"}}, "bad"},
		"linux other port": {fake{goos: "linux", ports: []listener{{ip: "::", port: 2022, process: "sshd"}}}, "bad"},
	} {
		c.f.files = config
		if got := status(sshPassword(ctx, c.f.env())); got != c.want {
			t.Errorf("%s: %s, want %s", name, got, c.want)
		}
	}
	// openSUSE keeps the main file elsewhere; and a server without settings we know is never passed over in silence.
	suse := fake{goos: "linux", ports: anySSH, files: map[string]string{"/usr/etc/ssh/sshd_config": "Include /etc/ssh/sshd_config.d/*.conf\n", "/etc/ssh/sshd_config.d/x.conf": "PermitRootLogin yes\n"}}
	if got := status(sshRoot(ctx, suse.env())); got != "bad" {
		t.Error("openSUSE:", got)
	}
	suse.files = nil
	if got := status(sshPassword(ctx, suse.env())) + status(sshRoot(ctx, suse.env())); got != "unknownunknown" {
		t.Error("no settings:", got)
	}
}

func TestSSHDefaultsOfFreeBSD(t *testing.T) {
	for text, want := range map[string]string{
		"":                                  "bad",
		"PasswordAuthentication no\n":       "bad", // PAM still asks for it
		"KbdInteractiveAuthentication no\n": "ok",
		"UsePAM no\n":                       "ok",
		"UsePAM no\nPasswordAuthentication yes\n": "bad",
	} {
		f := fake{goos: "freebsd", ports: anySSH, files: map[string]string{"/etc/ssh/sshd_config": text}}
		if got := status(sshPassword(context.Background(), f.env())); got != want {
			t.Errorf("%q: %s, want %s", text, got, want)
		}
	}
}

func TestOldPackageLists(t *testing.T) {
	const month = 30 * 24 * time.Hour
	for name, c := range map[string]struct {
		program, command, list string
		files                  map[string]string
		update                 string
	}{
		"zypper":     {"zypper", "zypper --non-interactive --no-refresh list-updates", "/var/cache/zypp/raw/oss/repodata/repomd.xml", nil, "zypper update"},
		"tumbleweed": {"zypper", "zypper --non-interactive --no-refresh list-updates", "/var/cache/zypp/raw/oss/repodata/repomd.xml", map[string]string{"/etc/os-release": "ID=\"opensuse-tumbleweed\"\n"}, "zypper dup"},
		"dnf":        {"dnf", "dnf -q --cacheonly check-update", "/var/cache/dnf/base-1/repodata/primary.xml.gz", nil, "dnf upgrade"},
		"dnf5":       {"dnf", "dnf -q --cacheonly check-update", "/var/cache/libdnf5/base-1/repodata/repomd.xml", nil, "dnf upgrade"},
		"apk":        {"apk", "apk version -l <", "/var/cache/apk/APKINDEX.1.tar.gz", nil, "apk upgrade"},
	} {
		f := fake{goos: "linux", programs: []string{c.program}, output: map[string]string{c.command: ""}, files: withFile(c.files, c.list, "")}
		if got := updates(context.Background(), f.env()); got.Status != "ok" {
			t.Errorf("%s, new list: %s", name, got.Status)
		}
		f.ages = map[string]time.Duration{c.list: month}
		if got := updates(context.Background(), f.env()); got.Status != "unknown" || !strings.Contains(commands(got), c.update) {
			t.Errorf("%s, old list: %s %s", name, got.Status, commands(got))
		}
	}
}

func TestPortsBehindAFirewall(t *testing.T) {
	f := fake{goos: "linux", programs: []string{"ufw"}, files: map[string]string{"/etc/ufw/ufw.conf": "ENABLED=yes\n"}}
	for name, c := range map[string]struct {
		l    listener
		want string
	}{
		"database":         {listener{ip: "0.0.0.0", port: 5432, process: "postgres"}, "warn"},
		"docker goes past": {listener{ip: "0.0.0.0", port: 5432, process: "docker-proxy"}, "bad"},
		"known program":    {listener{ip: "0.0.0.0", port: 8000, process: "x"}, "ok"},
		"unknown program":  {listener{ip: "0.0.0.0", port: 8000}, "warn"},
	} {
		f.ports = []listener{c.l}
		got := openPorts(context.Background(), f.env())
		if got.Status != c.want {
			t.Errorf("%s: %s, want %s", name, got.Status, c.want)
		}
		if c.want == "warn" && !strings.Contains(commands(got), "ufw status") {
			t.Errorf("%s: no way to see the rules: %s", name, commands(got))
		}
	}
	f.ports = nil
	if got := openPorts(context.Background(), f.env()); !strings.Contains(got.Why.EN, "UDP") {
		t.Error("UDP was not looked at:", got.Why.EN)
	}
}

func TestGuardMustWatchSSH(t *testing.T) {
	const ask = "fail2ban-client status"
	up := map[string]string{"systemctl is-active fail2ban": "active\n"}
	ssh := map[string]string{"/etc/ssh/sshd_config": "", "/etc/rc.conf": "sshd_enable=YES\nsshguard_enable=YES\n"}
	const conf = "/usr/local/etc/sshguard.conf"
	pf := withFile(ssh, conf, "BACKEND=\"/usr/local/libexec/sshg-fw-pf\"\n")
	for name, c := range map[string]struct {
		f    fake
		want string
		has  string
	}{
		"nothing":        {fake{goos: "linux", programs: []string{"pacman", "systemctl"}}, "warn", "[sshd]"},
		"debian":         {fake{goos: "linux", programs: []string{"apt-get", "systemctl"}}, "warn", "apt install fail2ban"},
		"not root":       {fake{goos: "linux", programs: []string{"pacman", "systemctl"}, output: up}, "unknown", "fail2ban-client status sshd"},
		"no jail":        {fake{goos: "linux", admin: true, programs: []string{"pacman", "systemctl"}, output: withFile(up, ask, "Status\n|- Number of jail:\t0\n`- Jail list:\t\n")}, "warn", "restart fail2ban"},
		"jail":           {fake{goos: "linux", admin: true, programs: []string{"pacman", "systemctl"}, output: withFile(up, ask, "Status\n|- Number of jail:\t1\n`- Jail list:\tsshd\n")}, "ok", ""},
		"bsd as shipped": {fake{goos: "freebsd", files: withFile(ssh, conf, "#BACKEND=\"/usr/local/libexec/sshg-fw-hosts\"\n")}, "warn", "BACKEND="},
		"bsd null":       {fake{goos: "freebsd", files: withFile(ssh, conf, "BACKEND=/usr/local/libexec/sshg-fw-null\n")}, "warn", ""},
		"bsd no rule":    {fake{goos: "freebsd", files: withFile(pf, "/etc/pf.conf", "block in\n")}, "warn", "<sshguard>"},
		"bsd pf":         {fake{goos: "freebsd", files: withFile(pf, "/etc/pf.conf", "table <sshguard> persist\nblock in quick from <sshguard>\n")}, "ok", ""},
	} {
		c.f.ports = anySSH
		if c.f.files == nil {
			c.f.files = ssh
		}
		if got := sshGuard(context.Background(), c.f.env()); status(got) != c.want || !strings.Contains(commands(got), c.has) {
			t.Errorf("%s: %s, want %s: %s", name, status(got), c.want, commands(got))
		}
	}
}

func TestFileVaultWarnsAboutRestarts(t *testing.T) {
	f := fake{goos: "darwin", output: map[string]string{"fdesetup status": "FileVault is Off."}}
	c := encryption(context.Background(), f.env())
	if !strings.Contains(c.Fix.EN, "After each restart") || !strings.Contains(c.Fix.TR, "yeniden başlatmada") {
		t.Error(c.Fix)
	}
}

func TestPanicStaysInItsCheck(t *testing.T) {
	got := runChecks(context.Background(), fake{goos: "linux"}.env(), []check{
		{id: "broken", name: guardTitle, look: func(context.Context, *env) *Check { panic("index out of range") }},
		{id: "fine", look: func(context.Context, *env) *Check { return okay(guardTitle, guardTitle) }},
	})
	if len(got) != 2 || got[0].Status != "unknown" || got[1].Status != "ok" {
		t.Fatalf("%+v", got)
	}
}

func TestPortsAreListedOnce(t *testing.T) {
	calls := 0
	e := fake{goos: "linux"}.env()
	e.listeners = func(context.Context) ([]listener, error) { calls++; return anySSH, nil }
	runChecks(context.Background(), e, networkChecks())
	if calls != 1 {
		t.Error("listed", calls, "times")
	}
}

// As root nothing may run that another account could have put there.
func TestAdminSkipsForeignPrograms(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs files that do not belong to root")
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "sh"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "linked")
	if err := os.Symlink("/bin/sh", link); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(filepath.ListSeparator)+"/bin")
	if p, _ := findProgram("sh", false); p != filepath.Join(dir, "sh") {
		t.Error("normal account:", p)
	}
	if p, ok := findProgram("sh", true); !ok || p != "/bin/sh" {
		t.Error("administrator:", p, ok)
	}
	if onlyRootWrites(link) {
		t.Error("a link in a foreign folder can be changed at any time")
	}
	if _, ok := findProgram("socketfilterfw", false); ok {
		t.Error("socketfilterfw must be called by its full path")
	}
}
