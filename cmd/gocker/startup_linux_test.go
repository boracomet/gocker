package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestReadProgramUsesRunningImage(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	want, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	got, err := readProgram(filepath.Join(t.TempDir(), "absent"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatal("relocation source differs from the running executable")
	}
}
