package service

import (
	"bytes"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestLogIsLimited(t *testing.T) {
	defer func(n int64) { maxLog = n }(maxLog)
	maxLog = 100
	path := LogFile(filepath.Join(t.TempDir(), "data"))
	l, err := OpenLog(path)
	if err != nil {
		t.Fatal(err)
	}
	line := []byte(strings.Repeat("x", 39) + "\n")
	for range 7 {
		if _, err := l.Write(line); err != nil {
			t.Fatal(err)
		}
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	sizes := func() (now, old int) {
		a, _ := os.ReadFile(path)
		b, _ := os.ReadFile(path + ".old")
		return bytes.Count(a, line), bytes.Count(b, line)
	}
	if now, old := sizes(); now != 1 || old != 2 {
		t.Fatalf("%d lines now, %d put aside", now, old)
	}

	// The next start goes on in the same file and counts what is in it.
	if l, err = OpenLog(path); err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	_, _ = l.Write(line)
	if now, old := sizes(); now != 2 || old != 2 {
		t.Fatalf("after a new start: %d lines now, %d put aside", now, old)
	}
	_, _ = l.Write(bytes.Repeat(line, 5)) // a line that is too long alone is still kept
	if now, old := sizes(); now != 5 || old != 2 {
		t.Fatalf("a long line: %d lines now, %d put aside", now, old)
	}
	if st, err := os.Stat(path); err != nil || runtime.GOOS != "windows" && st.Mode().Perm() != 0o600 {
		t.Fatalf("others may read the log: %v, %v", st, err)
	}
}

func TestTrim(t *testing.T) {
	defer func(n int64) { maxLog = n }(maxLog)
	maxLog = 3
	path := filepath.Join(t.TempDir(), "out.log")
	for content, want := range map[string]string{"abc": "abc", "abcd": ""} {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		Trim(path)
		if b, err := os.ReadFile(path); err != nil || string(b) != want {
			t.Errorf("%q became %q, %v", content, b, err)
		}
	}
	Trim(path + ".none")
}

// A crash is written by the runtime, not by the logger, and a Windows service has no standard error.
func TestCrashIsInTheLog(t *testing.T) {
	if path := os.Getenv("GOCKER_TEST_CRASH"); path != "" {
		l, err := OpenLog(path)
		if err != nil {
			t.Fatal(err)
		}
		slog.SetDefault(slog.New(slog.NewTextHandler(l, nil)))
		slog.Error("before the crash")
		go panic("something is broken")
		select {}
	}
	path := filepath.Join(t.TempDir(), "gocker.log")
	cmd := exec.Command(os.Args[0], "-test.run=^TestCrashIsInTheLog$")
	cmd.Env = append(os.Environ(), "GOCKER_TEST_CRASH="+path)
	if err := cmd.Run(); err == nil {
		t.Fatal("the helper did not crash")
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if s := string(b); !strings.Contains(s, "before the crash") || !strings.Contains(s, "something is broken") || !strings.Contains(s, "log_test.go:") {
		t.Fatalf("got %s", s)
	}
}
