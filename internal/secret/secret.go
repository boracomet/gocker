// Package secret encrypts values before they reach the database.
package secret

import (
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"io/fs"
	"os"
	"path/filepath"

	"golang.org/x/crypto/argon2"
	"golang.org/x/crypto/chacha20poly1305"
)

const prefix = "v1:"

// Box seals and opens short values with XChaCha20-Poly1305.
type Box struct{ aead cipher.AEAD }

// Open loads the key file in dir, or derives the key from a passphrase. The first start makes the file.
func Open(dir, passphrase string) (*Box, error) {
	if passphrase != "" {
		salt := sha256.Sum256([]byte("gocker secret box"))
		return newBox(argon2.IDKey([]byte(passphrase), salt[:], 3, 64*1024, 2, chacha20poly1305.KeySize))
	}
	path := filepath.Join(dir, keyName)
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		raw, err = makeKeyFile(dir, path)
	}
	if err != nil {
		return nil, err
	}
	b, err := FromKeyFile(raw)
	if err != nil {
		return nil, damaged(path).With(err)
	}
	return b, nil
}

// FromKeyFile makes a Box from the content of a key file.
func FromKeyFile(raw []byte) (*Box, error) {
	key, err := base64.StdEncoding.DecodeString(string(raw))
	if err != nil {
		return nil, err
	}
	return newBox(key)
}

func newBox(key []byte) (*Box, error) {
	a, err := chacha20poly1305.NewX(key)
	if err != nil {
		return nil, err
	}
	return &Box{aead: a}, nil
}

// Seal encrypts plain. scope names where the value lives (e.g. "app_env:app_x:DB_URL");
// a value copied to another place cannot be opened there.
func (b *Box) Seal(scope, plain string) string {
	nonce := make([]byte, b.aead.NonceSize())
	_, _ = rand.Read(nonce)
	return prefix + base64.RawStdEncoding.EncodeToString(b.aead.Seal(nonce, nonce, []byte(plain), []byte(scope)))
}

// Open decrypts what Seal returned for the same scope. An empty value opens to "".
func (b *Box) Open(scope, sealed string) (string, error) {
	if sealed == "" {
		return "", nil
	}
	if len(sealed) < len(prefix) || sealed[:len(prefix)] != prefix {
		return "", errors.New("secret: unknown format")
	}
	raw, err := base64.RawStdEncoding.DecodeString(sealed[len(prefix):])
	if err != nil || len(raw) < b.aead.NonceSize() {
		return "", errors.New("secret: damaged value")
	}
	n := b.aead.NonceSize()
	plain, err := b.aead.Open(nil, raw[:n], raw[n:], []byte(scope))
	if err != nil {
		return "", errors.New("secret: cannot decrypt, the key does not match")
	}
	return string(plain), nil
}
