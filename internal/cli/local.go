package cli

import (
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
)

// LocalEndpoint is published in the panel's private running file on each start.
// The saved sign-in remembers that file, so it can follow the same installation
// when the loopback port and certificate change.
type LocalEndpoint struct {
	Addr       string `json:"addr"`
	Pin        string `json:"pin"`
	BrowserURL string `json:"browserURL"`
}

var errLocalIdentity = problem("local_identity",
	"Could not verify the panel on this machine. Check that Gocker is running and try again.",
	"Bu makinedeki panel doğrulanamadı. Gocker'ın çalıştığını kontrol edip yeniden deneyin.")

func (s *session) loginPanel(address, token, localFile string, fromEnv bool) (*panel, error) {
	if localFile == "" {
		return s.newPanel(address, token, fromEnv)
	}
	if !filepath.IsAbs(localFile) {
		return nil, errLocalIdentity
	}
	var info struct {
		Local LocalEndpoint `json:"local"`
	}
	b, err := os.ReadFile(localFile)
	if err != nil {
		return nil, errLocalIdentity.With(err)
	}
	if err := json.Unmarshal(b, &info); err != nil {
		return nil, errLocalIdentity.With(err)
	}
	host, port, splitErr := net.SplitHostPort(info.Local.Addr)
	pin, pinErr := hex.DecodeString(info.Local.Pin)
	if splitErr != nil || host != "127.0.0.1" || port == "" || pinErr != nil || len(pin) != sha256.Size {
		return nil, errLocalIdentity
	}
	p, err := s.newPanel("https://"+info.Local.Addr, token, fromEnv)
	if err != nil {
		return nil, err
	}
	p.address, err = parseAddress(info.Local.BrowserURL)
	if err != nil {
		return nil, errLocalIdentity.With(err)
	}
	p.local = true
	t := p.http.Transport.(*http.Transport)
	t.Proxy = nil
	t.TLSClientConfig = &tls.Config{
		MinVersion: tls.VersionTLS13,
		// The running file pins the exact leaf instead of trusting public roots.
		InsecureSkipVerify: true,
		VerifyConnection: func(cs tls.ConnectionState) error {
			if len(cs.PeerCertificates) == 0 || sha256.Sum256(cs.PeerCertificates[0].Raw) != [sha256.Size]byte(pin) {
				return errLocalIdentity.With(errors.New("local TLS certificate does not match the pin"))
			}
			return nil
		},
	}
	return p, nil
}
