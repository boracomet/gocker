package runtime

import (
	"os"
	"path/filepath"
	"testing"
)

// When the new file cannot be made, for example on a full disk, the log goes on as soon as it can.
func TestLogGoesOnAfterAFailedSwitch(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "log")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	l, err := newLogFile(filepath.Join(dir, "app.log"), 10)
	if err != nil {
		t.Fatal(err)
	}
	defer l.close()
	_, _ = l.Write([]byte("12345678\n"))
	l.mu.Lock()
	l.f.Close() // Windows removes no open file
	l.f = nil
	l.mu.Unlock()
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	_, _ = l.Write([]byte("lost\n"))
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	_, _ = l.Write([]byte("back\n"))
	if raw, err := os.ReadFile(filepath.Join(dir, "app.log")); err != nil || string(raw) != "back\n" {
		t.Errorf("%q %v", raw, err)
	}
}
