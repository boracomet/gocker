package runtime

import (
	"context"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strings"
	"time"
)

// inherited are the only variables of the panel that a program it starts can see.
// The panel's own GOCKER_* settings must never reach an app.
var inherited = map[bool][]string{
	false: {"PATH", "HOME", "USER", "LOGNAME", "SHELL", "LANG", "LC_ALL", "LC_CTYPE", "TZ", "TMPDIR"},
	true: {"PATH", "PATHEXT", "SystemRoot", "SystemDrive", "windir", "ComSpec", "TEMP", "TMP", "OS", "USERNAME", "USERPROFILE", "HOMEDRIVE", "HOMEPATH",
		"APPDATA", "LOCALAPPDATA", "ProgramData", "ALLUSERSPROFILE", "PUBLIC", "ProgramFiles", "ProgramFiles(x86)", "ProgramW6432", "CommonProgramFiles",
		"COMPUTERNAME", "NUMBER_OF_PROCESSORS", "PROCESSOR_ARCHITECTURE"},
}

// hostEnv returns a minimal environment for programs on this machine.
func hostEnv() map[string]string {
	env := map[string]string{"GIT_TERMINAL_PROMPT": "0"} // nobody is there to answer
	for _, k := range inherited[goruntime.GOOS == "windows"] {
		if v, ok := os.LookupEnv(k); ok {
			env[k] = v
		}
	}
	home, err := os.UserHomeDir()
	if goruntime.GOOS != "windows" {
		if err != nil { // system services often have no HOME
			home = "/"
			if u, err := user.Current(); err == nil && filepath.IsAbs(u.HomeDir) {
				home = u.HomeDir
			}
			// Never a shared folder like /tmp: tools run programs named in the settings they find at home.
		}
		env["HOME"] = home
		env["PATH"] = widerPath(env["PATH"], home)
	}
	return env
}

// widerPath adds the usual folders of language tools. A system service starts with a very short PATH
// and would not find node or go although the person has installed them.
func widerPath(path, home string) string {
	have := filepath.SplitList(path)
	for _, dir := range []string{
		"/usr/local/bin", "/usr/bin", "/bin", "/usr/local/sbin", "/usr/sbin", "/sbin",
		"/opt/homebrew/bin", "/opt/homebrew/sbin", "/usr/local/go/bin", "/snap/bin",
		home + "/.local/bin", home + "/.cargo/bin", home + "/.deno/bin", home + "/.bun/bin", home + "/go/bin",
		home + "/.docker/bin", home + "/.orbstack/bin", home + "/.rd/bin",
	} {
		if slices.Contains(have, dir) {
			continue
		}
		if st, err := os.Stat(dir); err == nil && st.IsDir() {
			have = append(have, dir)
		}
	}
	return strings.Join(have, string(os.PathListSeparator))
}

func envList(env map[string]string) []string {
	out := make([]string, 0, len(env))
	for k, v := range env {
		out = append(out, k+"="+v)
	}
	slices.Sort(out)
	return out
}

// findDocker returns the path of the docker command, or "".
func findDocker() string {
	if p, err := exec.LookPath("docker"); err == nil {
		return p
	}
	dirs := filepath.SplitList(hostEnv()["PATH"])
	name := "docker"
	if goruntime.GOOS == "windows" {
		name = "docker.exe"
		dirs = []string{filepath.Join(os.Getenv("ProgramFiles"), "Docker", "Docker", "resources", "bin")}
	}
	for _, d := range dirs {
		p := filepath.Join(d, name)
		if st, err := os.Stat(p); err == nil && st.Mode().IsRegular() && filepath.IsAbs(p) {
			return p
		}
	}
	return ""
}

// findBuildx returns a docker command that can use BuildKit, or "". A positive answer is remembered.
func (d *Docker) findBuildx(ctx context.Context) string {
	d.mu.Lock()
	known := d.buildx
	d.mu.Unlock()
	if known != "" {
		return known
	}
	docker := findDocker()
	if docker == "" {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, docker, "buildx", "version")
	cmd.Env = envList(hostEnv())
	cmd.WaitDelay = time.Second
	if cmd.Run() != nil {
		return ""
	}
	d.mu.Lock()
	d.buildx = docker
	d.mu.Unlock()
	return docker
}
