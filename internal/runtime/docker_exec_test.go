package runtime

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

func execFrame(stream byte, text string) string {
	head := []byte{stream, 0, 0, 0, 0, 0, 0, 0}
	binary.BigEndian.PutUint32(head[4:], uint32(len(text)))
	return string(head) + text
}

// runs adds a running container of this panel.
func (f *fakeEngine) runs(t *testing.T, d *Docker) string {
	id := f.add(labels{labelPanel: panelOf(t, d), labelManaged: "true", labelApp: "app_1"})
	f.containers[id].running = true
	return id
}

func TestDockerExec(t *testing.T) {
	f := newFakeEngine(t)
	d := f.driver(t.TempDir())
	id := f.runs(t, d)
	f.exec = func(on string, r execRequest, in io.Reader, out io.Writer) int {
		if on != id || !slices.Equal(r.Cmd, []string{"cat", "-n"}) || r.User != "db" || !slices.Contains(r.Env, "A=b c") || !r.AttachStdin || r.Tty {
			t.Errorf("%+v", r)
		}
		got, _ := io.ReadAll(in) // ends because our side says so
		_, _ = io.WriteString(out, frame(1, "out:"+string(got))+frame(2, "problem")+frame(1, "!"))
		return 3
	}
	var out, problem bytes.Buffer
	code, err := d.Exec(bg, id, core.ExecSpec{Cmd: []string{"cat", "-n"}, User: "db", Env: []string{"A=b c"}, Stdin: strings.NewReader("hello"), Stdout: &out, Stderr: &problem})
	if err != nil || code != 3 || out.String() != "out:hello!" || problem.String() != "problem" {
		t.Fatalf("%d %v %q %q", code, err, &out, &problem)
	}

	// Input that breaks off is never taken for a complete one.
	broken := errors.New("damaged")
	if _, err := d.Exec(bg, id, core.ExecSpec{Cmd: []string{"cat", "-n"}, User: "db", Env: []string{"A=b c"}, Stdin: iotest.ErrReader(broken)}); !errors.Is(err, broken) {
		t.Fatalf("%v", err)
	}

	f.mu.Lock()
	f.containers[id].running = false
	f.mu.Unlock()
	if _, err := d.Exec(bg, id, core.ExecSpec{Cmd: []string{"true"}}); !errors.Is(err, errNotRunning) {
		t.Errorf("a stopped container: %v", err)
	}
	other := f.add(labels{labelApp: "app_1"})
	if _, err := d.Exec(bg, other, core.ExecSpec{Cmd: []string{"true"}}); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("somebody else's container: %v", err)
	}
}

func TestDockerExecTerminal(t *testing.T) {
	f := newFakeEngine(t)
	d := f.driver(t.TempDir())
	id := f.runs(t, d)
	ended := make(chan string, 1)
	f.exec = func(_ string, r execRequest, in io.Reader, out io.Writer) int {
		if !r.Tty || !slices.Equal(r.ConsoleSize, []uint{24, 80}) {
			t.Errorf("%+v", r)
		}
		_, _ = io.WriteString(out, "$ ")
		_, _ = io.Copy(out, in) // a terminal repeats what is typed
		return 0
	}
	ctx, cancel := context.WithCancel(bg)
	in, typed := io.Pipe()
	screen, out := io.Pipe()
	sizes := make(chan core.TermSize, 1)
	go func() {
		_, err := d.Exec(ctx, id, core.ExecSpec{Cmd: []string{"sh"}, TTY: true, Size: core.TermSize{Rows: 24, Cols: 80}, Resize: sizes, Stdin: in, Stdout: out})
		ended <- err.Error()
	}()
	buf := make([]byte, 5)
	_, _ = typed.Write([]byte("ls\n"))
	if _, err := io.ReadFull(screen, buf); err != nil || string(buf) != "$ ls\n" {
		t.Fatalf("%q %v", buf, err)
	}
	sizes <- core.TermSize{Rows: 50, Cols: 120}
	eventually(t, "the new size", func() bool { return f.did("POST /exec/") && strings.Contains(sizesOf(f), "50x120") })

	// When the person leaves, the shell must not stay behind in the container.
	cancel()
	select {
	case why := <-ended:
		if why != context.Canceled.Error() {
			t.Error(why)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("it goes on")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if !slices.ContainsFunc(mapsValues(f.execs), func(x *fakeExec) bool { return len(x.req.Cmd) == 5 && x.req.Cmd[2] == endScript }) {
		t.Error("nothing ended the shell")
	}
}

func sizesOf(f *fakeEngine) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	all := ""
	for _, x := range f.execs {
		all += strings.Join(x.sizes, " ") + " "
	}
	return all
}

func mapsValues(m map[string]*fakeExec) (out []*fakeExec) {
	for _, x := range m {
		out = append(out, x)
	}
	return out
}
