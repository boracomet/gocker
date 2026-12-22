package security

import (
	"strings"

	"github.com/boracomet/gocker/internal/core"
)

// packageManager names the tool that updates a Linux system, "" when none is known.
func packageManager(e *env) string {
	for _, m := range [][2]string{{"apt-get", "apt"}, {"dnf", "dnf"}, {"zypper", "zypper"}, {"apk", "apk"}, {"pacman", "pacman"}} {
		if e.has(m[0]) {
			return m[1]
		}
	}
	return ""
}

// asRoot prefixes sudo where it is usual; Alpine and FreeBSD often do not have it.
func asRoot(e *env, command string) string {
	if e.goos == "freebsd" || packageManager(e) == "apk" {
		return command
	}
	return "sudo " + command
}

// rootLabel reminds people on systems without sudo to become administrator first.
func rootLabel(e *env, what core.Text) core.Text {
	if e.goos == "freebsd" || packageManager(e) == "apk" {
		return core.T(what.EN+" (as root)", what.TR+" (root olarak)")
	}
	return what
}

func rootCmd(e *env, en, tr, command string) Command {
	return Command{Label: rootLabel(e, core.T(en, tr)), Command: asRoot(e, command)}
}

// assignments reads the KEY=value lines of a shell-style file, in lower case. The last one counts.
func assignments(text string) map[string]string {
	out := map[string]string{}
	for line := range strings.Lines(text) {
		line, _, _ = strings.Cut(line, "#")
		if k, v, ok := strings.Cut(strings.TrimSpace(line), "="); ok {
			out[strings.ToLower(k)] = strings.ToLower(strings.Trim(v, " \t\"'"))
		}
	}
	return out
}

// rcConf reads which services FreeBSD starts.
func rcConf(e *env) (map[string]string, error) {
	text, err := e.read("/etc/rc.conf")
	if err != nil {
		return nil, err
	}
	local, _ := e.read("/etc/rc.conf.local")
	return assignments(text + "\n" + local), nil
}

// osID is the short name of a Linux distribution, e.g. "debian".
func osID(e *env) string {
	text, _ := e.read("/etc/os-release")
	return assignments(text)["id"]
}
