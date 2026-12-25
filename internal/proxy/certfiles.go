package proxy

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Host names have no + in them.
const (
	accountFile = "acme_account+key"
	pauseFile   = "acme_pauses+json"
)

// certFiles is the folder with the account key and the certificates. The file of a host is called like the
// host, with _ for a star, and holds its key and its certificates as PEM.
type certFiles string

func (d certFiles) path(name string) string {
	return filepath.Join(string(d), strings.ReplaceAll(filepath.Base(name), "*", "_")) // Windows allows no star in a file name
}

// cert returns the kept certificate of a host, or nil when a new one is needed. It does not look at the
// beginning of its time: when the clock of this machine is behind, visitors can still use it.
func (d certFiles) cert(host string, now time.Time) *tls.Certificate {
	data, err := os.ReadFile(d.path(host))
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			slog.Warn("a certificate cannot be read", "host", host, "err", err)
		}
		return nil
	}
	cert, err := readPair(host, data)
	if err != nil {
		d.setAside(host, err)
		return nil
	}
	if !now.Before(cert.Leaf.NotAfter) {
		return nil
	}
	return cert
}

// account returns the key of our account at an authority, by the name of its file, and makes one at the first time.
func (d certFiles) account(name string) (*ecdsa.PrivateKey, error) {
	data, err := os.ReadFile(d.path(name))
	if err == nil {
		block, _ := pem.Decode(data)
		if block != nil {
			var key *ecdsa.PrivateKey
			if key, err = x509.ParseECPrivateKey(block.Bytes); err == nil {
				return key, nil
			}
		}
		d.setAside(name, err) // an account costs nothing, a missing certificate does
	} else if !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	if data, err = keyPEM(key); err != nil {
		return nil, err
	}
	return key, d.write(name, data)
}

// pauses reads how long the authority wants to be left alone, by host.
func (d certFiles) pauses() map[string]pause {
	all := map[string]pause{}
	data, err := os.ReadFile(d.path(pauseFile))
	if err == nil {
		err = json.Unmarshal(data, &all)
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		slog.Warn("the waits for certificates cannot be read", "err", err)
	}
	if all == nil {
		all = map[string]pause{}
	}
	return all
}

func (d certFiles) keepPauses(all map[string]pause) error {
	data, err := json.Marshal(all)
	if err != nil {
		return err
	}
	return d.write(pauseFile, data)
}

// setAside keeps a damaged file for people, but out of the way. A power cut can leave one behind.
func (d certFiles) setAside(name string, why error) {
	err := os.Rename(d.path(name), d.path(name)+".damaged")
	slog.Warn("a damaged file in the folder for certificates was put aside", "file", name, "why", why, "err", err)
}

// write replaces a file in one step and only after its content has reached the disk.
func (d certFiles) write(name string, data []byte) error {
	if err := prepareDir(string(d)); err != nil {
		return err
	}
	f, err := os.CreateTemp(string(d), "new-*.tmp") // 0600
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(f.Name(), d.path(name))
	}
	if err != nil {
		_ = os.Remove(f.Name())
	}
	return err
}

// prepareDir makes the certificate folder private, also when it already exists. On Windows it takes over
// the rights of the data folder, which only lets in Gocker and administrators.
func prepareDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	return os.Chmod(dir, 0o700)
}

func keyPEM(key *ecdsa.PrivateKey) ([]byte, error) {
	der, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: der}), nil
}

// readPair reads the file of a host and checks that everything in it belongs together.
func readPair(host string, data []byte) (*tls.Certificate, error) {
	cert, err := tls.X509KeyPair(data, data)
	if err != nil {
		return nil, err
	}
	if cert.Leaf == nil {
		if cert.Leaf, err = x509.ParseCertificate(cert.Certificate[0]); err != nil {
			return nil, err
		}
	}
	return &cert, cert.Leaf.VerifyHostname(host)
}
