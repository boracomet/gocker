package service

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// As when a virus scanner looks at a program that was just written.
func TestRenameWaitsForTheScanner(t *testing.T) {
	from, to := filepath.Join(t.TempDir(), "a.exe"), filepath.Join(t.TempDir(), "b.exe")
	if err := os.WriteFile(from, []byte("program"), 0o700); err != nil {
		t.Fatal(err)
	}
	name, err := windows.UTF16PtrFromString(from)
	if err != nil {
		t.Fatal(err)
	}
	held, err := windows.CreateFile(name, windows.GENERIC_READ, 0, nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(from, to); err == nil {
		t.Fatal("nothing held the file")
	}
	time.AfterFunc(500*time.Millisecond, func() { _ = windows.CloseHandle(held) })
	if err := Rename(from, to); err != nil {
		t.Fatal(err)
	}
	if raw, err := os.ReadFile(to); err != nil || string(raw) != "program" {
		t.Fatal(string(raw), err)
	}
	if err := Rename(from, to); !os.IsNotExist(err) {
		t.Fatal("a file that is not there: ", err)
	}
}
