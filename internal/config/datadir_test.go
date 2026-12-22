package config

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestMakeDataDir(t *testing.T) {
	clear(t)
	dir := filepath.Join(t.TempDir(), "a", "gocker")
	c := Config{DataDir: dir}
	for range 2 { // the second time it is there already
		if err := c.MakeDataDir(); err != nil {
			t.Fatal(err)
		}
	}
	st, err := os.Stat(dir)
	if err != nil || !st.IsDir() {
		t.Fatalf("%v, %v", st, err)
	}
	if runtime.GOOS != "windows" && st.Mode().Perm() != 0o700 {
		t.Fatalf("others may look into the data folder: %v", st.Mode())
	}
	file := filepath.Join(dir, "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := (Config{DataDir: file}).MakeDataDir(); err == nil {
		t.Fatal("a file was taken for a folder")
	}
}
