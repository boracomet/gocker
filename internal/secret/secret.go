// Package secret encrypts values before they reach the database.
package secret

import (
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/crypto/argon2"
	"golang.org/x/crypto/chacha20poly1305"
)

const prefix = "v1:"

// Box seals and opens short values with XChaCha20-Poly1305.
type Box struct{ aead cipher.AEAD }

// Open loads the key file in dir (created on first use), or derives the key from a passphrase.
func Open(dir, passphrase string) (*Box, error) {
	if passphrase != "" {
		salt := sha256.Sum256([]byte("gocker secret box"))
		return newBox(argon2.IDKey([]byte(passphrase), salt[:], 3, 64*1024, 2, chacha20poly1305.KeySize))
	}
	path := filepath.Join(dir, "secret.key")
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		key := make([]byte, chacha20poly1305.KeySize)
		_, _ = rand.Read(key)
		b = []byte(base64.StdEncoding.EncodeToString(key))
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return nil, err
		}
		if _, err = f.Write(b); err == nil {
			err = f.Sync()
		}
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			return nil, err
		}
	} else if err != nil {
		return nil, err
	}
	key, err := base64.StdEncoding.DecodeString(string(b))
	if err != nil {
		return nil, fmt.Errorf("%s is damaged: %w", path, err)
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
