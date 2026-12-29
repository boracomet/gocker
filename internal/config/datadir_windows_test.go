package config

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"

	"github.com/boracomet/gocker/internal/core"
)

// rights returns the access list of a file or folder as text.
func rights(t *testing.T, path string) string {
	t.Helper()
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	return sd.String()
}

// Nobody else on the machine may enter the folder, or read what is written into it later.
func TestDataDirIsClosed(t *testing.T) {
	clear(t)
	all := t.TempDir()
	t.Setenv("ProgramData", all)
	old := filepath.Join(all, "from an earlier Gocker")
	if err := os.Mkdir(old, 0o700); err != nil { // open to everybody the parent lets in
		t.Fatal(err)
	}
	for _, dir := range []string{filepath.Join(all, "Gocker"), old, filepath.Join(t.TempDir(), "elsewhere")} {
		if err := (Config{DataDir: dir}).MakeDataDir(); err != nil {
			t.Fatal(err)
		}
		key := filepath.Join(dir, "secret.key")
		if err := os.WriteFile(key, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		if r := rights(t, dir); !strings.Contains(r, "D:P") {
			t.Errorf("%s takes over the rights of its parent: %s", dir, r)
		}
		for _, path := range []string{dir, key} {
			r := rights(t, path)
			if strings.Count(r, "(") != 3 || !strings.Contains(r, ";SY)") || !strings.Contains(r, ";BA)") {
				t.Errorf("%s: %s", path, r)
			}
		}
	}
}

func TestDataDirOfTheService(t *testing.T) {
	if !windows.GetCurrentProcessToken().IsElevated() {
		t.Skip("needs an administrator")
	}
	clear(t)
	t.Setenv("ProgramData", t.TempDir())
	t.Setenv("GOCKER_SERVICE", "1")
	c := Config{DataDir: SystemDataDir()}
	for range 2 {
		if err := c.MakeDataDir(); err != nil {
			t.Fatal(err)
		}
	}
	if r := rights(t, c.DataDir); !strings.HasPrefix(r, "O:BA") || strings.Count(r, "(") != 2 {
		t.Fatalf("got %s", r)
	}
}

func TestForeignFolderIsRefused(t *testing.T) {
	clear(t)
	all := t.TempDir()
	t.Setenv("ProgramData", all)
	dir := filepath.Join(all, "Gocker")
	if err := os.WriteFile(dir, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	refused := func(err error) bool {
		var e *core.Error
		return errors.As(err, &e) && e.Code == "foreign_data_folder" && strings.Contains(e.Message.TR, dir)
	}
	if err := (Config{DataDir: dir}).MakeDataDir(); !refused(err) {
		t.Fatalf("a file: %v", err)
	}
	if windows.GetCurrentProcessToken().IsElevated() {
		return // everything an administrator makes belongs to the administrators
	}
	if err := errors.Join(os.Remove(dir), os.Mkdir(dir, 0o700)); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOCKER_SERVICE", "1") // for the service, an ordinary account is somebody else
	if err := (Config{DataDir: dir}).MakeDataDir(); !refused(err) {
		t.Fatalf("a folder of an ordinary account: %v", err)
	}
}

func allowOtherReaders(t *testing.T, path, flags string) {
	t.Helper()
	self, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	sd, err := windows.SecurityDescriptorFromString("D:P(A;" + flags + ";FA;;;SY)(A;" + flags +
		";FA;;;BA)(A;" + flags + ";FA;;;" + self.User.Sid.String() + ")(A;" + flags + ";FR;;;WD)")
	if err != nil {
		t.Fatal(err)
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		t.Fatal(err)
	}
	if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil); err != nil {
		t.Fatal(err)
	}
}

func TestExistingDataDirDropsOtherReaders(t *testing.T) {
	clear(t)
	parent := t.TempDir()
	t.Setenv("ProgramData", parent)
	for _, dir := range []string{filepath.Join(parent, "Gocker"), t.TempDir()} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		allowOtherReaders(t, dir, "OICI")
		for _, name := range []string{"secret.key", DatabaseFile, DatabaseFile + "-wal", ServiceFile + ".new"} {
			path := filepath.Join(dir, name)
			if err := os.WriteFile(path, []byte("fixture"), 0o600); err != nil {
				t.Fatal(err)
			}
			allowOtherReaders(t, path, "") // protected explicit ACEs survive parent changes
		}

		if err := (Config{DataDir: dir}).MakeDataDir(); err != nil {
			t.Fatal(err)
		}
		future := filepath.Join(dir, DatabaseFile+"-journal")
		if err := os.WriteFile(future, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		for _, path := range []string{dir, filepath.Join(dir, "secret.key"), filepath.Join(dir, DatabaseFile),
			filepath.Join(dir, DatabaseFile+"-wal"), filepath.Join(dir, ServiceFile+".new"), future} {
			r := rights(t, path)
			if strings.Contains(r, ";WD)") || strings.Count(r, "(") != 3 {
				t.Errorf("%s still grants access outside the private ACL: %s", path, r)
			}
		}
	}
}

func TestLoadSecuresSettingsOutsideConfiguredDataDir(t *testing.T) {
	clear(t)
	t.Setenv("AppData", t.TempDir())
	data := filepath.Join(t.TempDir(), "custom")
	t.Setenv("GOCKER_DATA", data)
	dir, err := defaultDataDir()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, ServiceFile)
	if err := os.WriteFile(path, []byte("GOCKER_DB=postgres://user:fixture@db/gocker\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	allowOtherReaders(t, path, "")
	cfg, err := Load()
	if err != nil || cfg.DataDir != data || cfg.Database != "postgres://user:fixture@db/gocker" {
		t.Fatalf("Load: %+v, %v", cfg, err)
	}
	if r := rights(t, path); strings.Contains(r, ";WD)") {
		t.Errorf("settings still grant access outside the private ACL: %s", r)
	}
}
