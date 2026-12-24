package engine

import (
	"context"
	"os"
	"path/filepath"
	goruntime "runtime"
	"testing"
	"time"
)

// TestRealPrograms downloads what the makers offer today, more than a gigabyte, and checks and copies it like a real
// installation does. Nothing is opened, and nothing is put among the programs of the machine.
func TestRealPrograms(t *testing.T) {
	if os.Getenv("GOCKER_ENGINE_TEST") != "1" {
		t.Skip("GOCKER_ENGINE_TEST is not 1")
	}
	s := New(Options{Driver: &fake{}, DataDir: t.TempDir()})
	s.apps = t.TempDir()
	switch goruntime.GOOS {
	case "darwin":
		real := s.exec
		s.exec = func(ctx context.Context, out *job, env []string, name string, args ...string) error {
			if filepath.Base(name) == "open" {
				return nil
			}
			return real(ctx, out, env, name, args...)
		}
		for _, m := range macApps {
			j := &job{}
			began := time.Now()
			if err := s.installOnMac(t.Context(), j, m); err != nil || !exists(filepath.Join(s.apps, m.app, "Contents", "Info.plist")) {
				t.Fatalf("%s: %v\n%s", m.name, err, j.view().Output)
			}
			t.Logf("%s is there after %s", m.name, time.Since(began).Round(time.Second))
			other := macApps[0]
			if m.id == other.id {
				other = macApps[1]
			}
			if s.genuine(t.Context(), &job{}, other, filepath.Join(s.apps, m.app)) == nil {
				t.Errorf("%s passes as a program of the maker of %s", m.name, other.name)
			}
		}
	case "windows":
		j, file := &job{}, filepath.Join(t.TempDir(), "setup.exe")
		if err := s.fetch(t.Context(), j, "Docker Desktop", "https://"+windowsHost+"/win/main/"+s.arch()+"/Docker%20Desktop%20Installer.exe", file); err != nil {
			t.Fatal(err)
		}
		if err := s.powershell(t.Context(), j, checkSigned, file); err != nil {
			t.Fatalf("%v\n%s", err, j.view().Output)
		}
		t.Log(j.view().Output)
		if err := os.WriteFile(file+"2.exe", []byte("not a program"), 0o600); err != nil {
			t.Fatal(err)
		}
		if s.powershell(t.Context(), &job{}, checkSigned, file+"2.exe") == nil {
			t.Error("a file without signature passes")
		}
	default:
		t.Skip("nothing is downloaded this way here")
	}
}
