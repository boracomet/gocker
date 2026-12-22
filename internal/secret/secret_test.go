package secret

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestSealOpen(t *testing.T) {
	dir := t.TempDir()
	b, err := Open(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	sealed := b.Seal("app_env:a:KEY", "şifre 123")
	if strings.Contains(sealed, "123") || sealed == b.Seal("app_env:a:KEY", "şifre 123") {
		t.Fatal("a sealed value must hide its content and differ every time")
	}
	if got, err := b.Open("app_env:a:KEY", sealed); err != nil || got != "şifre 123" {
		t.Fatalf("got %q, %v", got, err)
	}
	if _, err := b.Open("app_env:b:KEY", sealed); err == nil {
		t.Fatal("a value moved to another place must not open")
	}
	if got, err := b.Open("x", ""); err != nil || got != "" {
		t.Fatalf("empty value: %q, %v", got, err)
	}
	for _, bad := range []string{"plain", "v1:", "v1:!!!", "v1:AAAA", sealed[:len(sealed)-2]} {
		if _, err := b.Open("app_env:a:KEY", bad); err == nil {
			t.Errorf("%q must not open", bad)
		}
	}

	// The same folder gives the same key, another folder a different one.
	again, err := Open(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	if got, err := again.Open("app_env:a:KEY", sealed); err != nil || got != "şifre 123" {
		t.Fatalf("after a restart: %q, %v", got, err)
	}
	other, err := Open(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := other.Open("app_env:a:KEY", sealed); err == nil {
		t.Fatal("another key must not open the value")
	}
}

func TestKeyFile(t *testing.T) {
	dir := t.TempDir()
	if _, err := Open(dir, ""); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "secret.key")
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && st.Mode().Perm() != 0o600 {
		t.Fatalf("the key file is readable by others: %v", st.Mode())
	}
	if err := os.WriteFile(path, []byte("c2hvcnQ="), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(dir, ""); err == nil {
		t.Fatal("a damaged key must be reported, not replaced")
	}
}

func TestPassphrase(t *testing.T) {
	dir := t.TempDir()
	a, err := Open(dir, "correct horse")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "secret.key")); !os.IsNotExist(err) {
		t.Fatal("no key file is needed with a passphrase")
	}
	sealed := a.Seal("s", "x")
	same, _ := Open(t.TempDir(), "correct horse")
	if got, err := same.Open("s", sealed); err != nil || got != "x" {
		t.Fatalf("same passphrase: %q, %v", got, err)
	}
	wrong, _ := Open(dir, "wrong")
	if _, err := wrong.Open("s", sealed); err == nil {
		t.Fatal("a wrong passphrase must not open the value")
	}
}
