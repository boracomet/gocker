package runtime

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func startTestTool(t *testing.T) (*Tool, string) {
	t.Helper()
	dir, out := t.TempDir(), &lockedBuffer{}
	note := filepath.Join(dir, "run_1.json")
	tool, err := StartTool(os.Args[0], []string{"helper", "serve"}, nil, dir, note, out)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { tool.Stop(time.Second) })
	for end := time.Now().Add(10 * time.Second); !strings.Contains(out.String(), "serving"); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("it said nothing: %q", out)
		}
	}
	if _, err := os.Stat(note); err != nil {
		t.Fatalf("nobody could find it after a crash: %v", err)
	}
	return tool, note
}

func ended(t *testing.T, tool *Tool, note string) {
	t.Helper()
	select {
	case <-tool.Done():
	case <-time.After(10 * time.Second):
		t.Fatal("it still runs")
	}
	if _, err := os.Stat(note); !os.IsNotExist(err) {
		t.Errorf("the note is still there: %v", err)
	}
}

func TestToolStops(t *testing.T) {
	tool, note := startTestTool(t)
	tool.Stop(5 * time.Second)
	ended(t, tool, note)
}

// After a crash of the panel only the note is left.
func TestToolOfAnEarlierRun(t *testing.T) {
	tool, note := startTestTool(t)
	EndTool(note)
	ended(t, tool, note)
	EndTool(note) // nothing to do any more

	// A note that names somebody else's program must not end it.
	other, kept := startTestTool(t)
	raw, err := os.ReadFile(kept)
	if err != nil {
		t.Fatal(err)
	}
	var l leftover
	if err := json.Unmarshal(raw, &l); err != nil {
		t.Fatal(err)
	}
	l.Start, l.Dir = "0"+l.Start, t.TempDir()
	wrong := filepath.Join(l.Dir, "run_2.json")
	if err := writeJSON(wrong, l); err != nil {
		t.Fatal(err)
	}
	EndTool(wrong)
	select {
	case <-other.Done():
		t.Error("a program with another start time and folder was ended")
	case <-time.After(300 * time.Millisecond):
	}
}

func TestFindTool(t *testing.T) {
	dir := t.TempDir()
	name := "gocker-test-tool"
	if goruntime.GOOS == "windows" {
		name += ".exe"
	}
	if FindTool(name) != "" {
		t.Fatal("found before it was there")
	}
	if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	if got := FindTool(name); got != filepath.Join(dir, name) {
		t.Errorf("found %q", got)
	}
}
