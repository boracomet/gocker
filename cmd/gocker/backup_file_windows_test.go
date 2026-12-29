package main

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

func TestBackupFileIsPrivate(t *testing.T) {
	dir := t.TempDir()
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	// Make the destination pass an Everyone read ACE to child files.
	parent, err := windows.SecurityDescriptorFromString("D:P(A;;FA;;;" + user.User.Sid.String() + ")(A;OIIO;FR;;;WD)")
	if err != nil {
		t.Fatal(err)
	}
	dacl, _, err := parent.DACL()
	if err != nil {
		t.Fatal(err)
	}
	if err := windows.SetNamedSecurityInfo(dir, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "backup.tar.gz")
	f, err := createBackupFile(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	want, err := windows.SecurityDescriptorFromString("D:P(A;;FA;;;SY)(A;;FA;;;BA)(A;;FA;;;" + user.User.Sid.String() + ")")
	if err != nil {
		t.Fatal(err)
	}
	flags, _, err := sd.Control()
	if err != nil {
		t.Fatal(err)
	}
	_, gotACEs, _ := strings.Cut(sd.String(), "(")
	_, wantACEs, _ := strings.Cut(want.String(), "(")
	if flags&windows.SE_DACL_PROTECTED == 0 || gotACEs != wantACEs {
		t.Fatalf("backup permissions = %s; want %s", sd.String(), want.String())
	}

	if _, err := f.WriteString("backup"); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	for _, dest := range []string{path, path + ":stream"} {
		if other, err := createBackupFile(dest); err == nil {
			other.Close()
			t.Fatalf("opened %s", dest)
		} else if dest == path && !errors.Is(err, fs.ErrExist) {
			t.Fatalf("opening an existing backup: %v", err)
		}
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != "backup" {
		t.Fatalf("existing backup changed: %q, %v", got, err)
	}
}
