package secret

import (
	"crypto/rand"
	"encoding/base64"
	"errors"
	"io/fs"
	"os"
	"path/filepath"

	"golang.org/x/crypto/chacha20poly1305"

	"github.com/boracomet/gocker/internal/core"
)

const (
	keyName = "secret.key"
	dbName  = "gocker.db"
)

func missing(dir string) *core.Error {
	return &core.Error{Status: 500, Code: "key_missing", Message: core.Tf(
		"The encryption key is missing: %s holds a gocker.db but no secret.key. Put the secret.key that belongs to it back into this folder. If Gocker was set up with a passphrase, set GOCKER_SECRET to it.",
		"Şifreleme anahtarı eksik: %s klasöründe gocker.db var ama secret.key yok. Ona ait secret.key dosyasını bu klasöre geri koyun. Gocker bir parolayla kurulduysa GOCKER_SECRET değişkenine o parolayı yazın.", dir)}
}

func damaged(path string) *core.Error {
	return &core.Error{Status: 500, Code: "key_damaged", Message: core.Tf(
		"The key file %s is damaged. Put it back from a backup. If this is the very first start of Gocker, delete the file and start again.",
		"%s anahtar dosyası bozuk. Dosyayı bir yedekten geri koyun. Gocker ilk kez başlatılıyorsa dosyayı silip yeniden başlatın.", path)}
}

// makeKeyFile writes a new random key and returns the content of the key file, which may come from another
// process that was faster. It refuses next to a database: a new key opens nothing of what that holds.
func makeKeyFile(dir, path string) ([]byte, error) {
	if _, err := os.Lstat(filepath.Join(dir, dbName)); err == nil {
		raw, err := os.ReadFile(path) // the other process makes the key first and the database second
		if errors.Is(err, fs.ErrNotExist) {
			return nil, missing(dir)
		}
		return raw, err
	} else if !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	key := make([]byte, chacha20poly1305.KeySize)
	_, _ = rand.Read(key)
	raw := []byte(base64.StdEncoding.EncodeToString(key))

	// The final name only ever shows a complete file, also after a power cut. A link never replaces the key of
	// another process, a rename would.
	tmp, err := os.CreateTemp(dir, keyName+".*.tmp")
	if err != nil {
		return nil, err
	}
	defer os.Remove(tmp.Name())
	if err := finish(tmp, raw); err != nil {
		return nil, err
	}
	err = os.Link(tmp.Name(), path)
	if err != nil && !errors.Is(err, fs.ErrExist) { // some file systems have no links
		err = writeNew(path, raw)
	}
	if errors.Is(err, fs.ErrExist) {
		return os.ReadFile(path)
	}
	if err != nil {
		return nil, err
	}
	if d, err := os.Open(dir); err == nil { // so that the name does not get lost while the database stays
		_ = d.Sync()
		_ = d.Close()
	}
	return raw, nil
}

// writeNew writes a file that must not exist yet.
func writeNew(path string, raw []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if err := finish(f, raw); err != nil {
		_ = os.Remove(path)
		return err
	}
	return nil
}

func finish(f *os.File, raw []byte) error {
	_, err := f.Write(raw)
	if err == nil {
		err = f.Sync()
	}
	return errors.Join(err, f.Close())
}
