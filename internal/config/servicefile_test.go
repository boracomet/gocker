package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestServiceFile(t *testing.T) {
	home := t.TempDir()
	for _, k := range []string{"HOME", "XDG_CONFIG_HOME", "AppData"} {
		t.Setenv(k, home)
	}
	data := filepath.Join(home, "my data")
	t.Setenv("GOCKER_DATA", data)
	t.Setenv("GOCKER_ADDR", "127.0.0.1:9000")
	t.Setenv("GOCKER_DB", "postgres://g:p%3D1@db/gocker?sslmode=require")
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if err := c.SaveServiceFile(); err != nil {
		t.Fatal(err)
	}
	// The next version takes the place of the file in one step: with a full disk the settings from before must stay.
	dir, err := defaultDataDir()
	if err != nil {
		t.Fatal(err)
	}
	before := filepath.Join(home, "before")
	if err := os.Link(filepath.Join(dir, ServiceFile), before); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOCKER_FRONT", "127.0.0.1")
	if err := c.SaveServiceFile(); err != nil {
		t.Fatal(err)
	}
	if raw, err := os.ReadFile(before); err != nil || strings.Contains(string(raw), "GOCKER_FRONT") {
		t.Errorf("the old settings were written over: %s %v", raw, err)
	}
	t.Setenv("GOCKER_FRONT", "")
	t.Setenv("GOCKER_DATA", "")
	t.Setenv("GOCKER_ADDR", "")
	t.Setenv("GOCKER_DB", "")
	if c, err = Load(); err != nil || c.DataDir != data || c.PanelAddr != "127.0.0.1:9000" || c.Source() != "postgres://g:p%3D1@db/gocker?sslmode=require" {
		t.Fatalf("%+v %v", c, err)
	}
	for range 2 {
		if err := RemoveServiceFile(); err != nil {
			t.Fatal(err)
		}
	}
}
