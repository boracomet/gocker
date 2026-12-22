package secret

import (
	"encoding/base64"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/boracomet/gocker/internal/core"
)

// A new key would hide everything the old one sealed, and seal new values with a key nobody knows about.
func TestNoNewKeyForAnOldDatabase(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, dbName), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := Open(dir, "")
	var e *core.Error
	if !errors.As(err, &e) || e.Code != "key_missing" || !strings.Contains(e.Message.EN, dir) || !strings.Contains(e.Message.TR, "GOCKER_SECRET") {
		t.Fatalf("got %v", err)
	}
	if left, _ := filepath.Glob(filepath.Join(dir, keyName+"*")); len(left) != 0 {
		t.Fatalf("a key was made: %v", left)
	}
	if _, err := Open(dir, "correct horse"); err != nil {
		t.Fatalf("a passphrase needs no file: %v", err)
	}
}

// The person must learn which file is damaged; an empty one is what an interrupted first start left behind.
func TestDamagedKeyNamesTheFile(t *testing.T) {
	for _, content := range []string{"", "c2hvcnQ=", "not base64 !"} {
		dir := t.TempDir()
		path := filepath.Join(dir, keyName)
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := Open(dir, "")
		var e *core.Error
		if !errors.As(err, &e) || e.Code != "key_damaged" || !strings.Contains(e.Message.EN, path) || !strings.Contains(e.Message.TR, path) {
			t.Errorf("%q: got %v", content, err)
		}
		if b, _ := os.ReadFile(path); string(b) != content {
			t.Errorf("%q was replaced", content)
		}
	}
}

// Several processes may start together the first time; all must work with one key.
func TestFirstStartTogether(t *testing.T) {
	dir := t.TempDir()
	boxes := make([]*Box, 16)
	var wg sync.WaitGroup
	for i := range boxes {
		wg.Go(func() {
			var err error
			if boxes[i], err = Open(dir, ""); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if t.Failed() {
		return
	}
	sealed := boxes[0].Seal("s", "x")
	for i, b := range boxes {
		if got, err := b.Open("s", sealed); err != nil || got != "x" {
			t.Fatalf("process %d has another key: %v", i, err)
		}
	}
	if left, _ := filepath.Glob(filepath.Join(dir, "*")); len(left) != 1 {
		t.Fatalf("files left behind: %v", left)
	}
}

// Some file systems have no links.
func TestWriteNew(t *testing.T) {
	path := filepath.Join(t.TempDir(), keyName)
	if err := writeNew(path, []byte("one")); err != nil {
		t.Fatal(err)
	}
	if err := writeNew(path, []byte("two")); !errors.Is(err, os.ErrExist) {
		t.Fatalf("got %v", err)
	}
	if b, _ := os.ReadFile(path); string(b) != "one" {
		t.Fatalf("the first key was replaced: %q", b)
	}
}

func TestFromKeyFile(t *testing.T) {
	dir := t.TempDir()
	b, err := Open(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, keyName))
	if err != nil {
		t.Fatal(err)
	}
	same, err := FromKeyFile(append(raw, '\n')) // an editor may have added a line end
	if err != nil {
		t.Fatal(err)
	}
	if got, err := same.Open("s", b.Seal("s", "x")); err != nil || got != "x" {
		t.Fatalf("got %q, %v", got, err)
	}
	if _, err := FromKeyFile([]byte(base64.StdEncoding.EncodeToString([]byte("short")))); err == nil {
		t.Fatal("a short key was accepted")
	}
}
