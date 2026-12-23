package runtime

import (
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"time"
)

// Tool is a helper program of Gocker itself, such as the one behind temporary addresses. It ends with the panel, and
// when the panel was killed, the next one ends it with EndTool.
type Tool struct {
	c    *child
	note string
}

// StartTool runs a program that uses home as its home folder. What it prints goes to out line by line.
// extra are variables only it gets. note is the file that remembers it while it runs.
func StartTool(exe string, args []string, extra map[string]string, home, note string, out io.Writer) (*Tool, error) {
	cmd := exec.Command(exe, args...)
	env := hostEnv()
	env["HOME"] = home // the settings of the person who installed it are not ours to use
	if goruntime.GOOS == "windows" {
		delete(env, "HOME")
		env["USERPROFILE"] = home
	}
	for k, v := range extra {
		env[k] = v
	}
	cmd.Dir, cmd.Env = home, envList(env)
	c, err := startChild(cmd, out, nil)
	if err != nil {
		return nil, err
	}
	writeNote(note, c.leader, home)
	return &Tool{c: c, note: note}, nil
}

// Done is closed when the program has ended, for whatever reason.
func (t *Tool) Done() <-chan struct{} { return t.c.exited }

// Stop asks the program to end and kills it after grace.
func (t *Tool) Stop(grace time.Duration) {
	t.c.end(grace)
	removeNote(t.note)
}

// EndTool ends what a note from an earlier run of the panel names, and removes the note.
func EndTool(note string) {
	raw, err := os.ReadFile(note)
	if err != nil {
		return
	}
	var l leftover
	if json.Unmarshal(raw, &l) == nil && l.PID > 1 && l.Start != "" {
		if err := endLeftover(l, time.Second); err != nil {
			slog.Warn("could not end a helper program from an earlier run", "pid", l.PID, "err", err)
		}
	}
	removeNote(note)
}

// FindTool returns the path of a program that is installed on this machine, or "".
func FindTool(name string) string {
	if p, err := exec.LookPath(name); err == nil && filepath.IsAbs(p) {
		return p
	}
	if goruntime.GOOS == "windows" {
		return ""
	}
	for _, d := range filepath.SplitList(hostEnv()["PATH"]) { // a service starts with a very short PATH
		p := filepath.Join(d, name)
		if st, err := os.Stat(p); err == nil && st.Mode().IsRegular() && st.Mode()&0o111 != 0 && filepath.IsAbs(p) {
			return p
		}
	}
	return ""
}
