package backup

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"math/big"
	"net"
	"time"
)

var errStandbyIdentity = errors.New("unexpected standby TLS key")

// Both the setup token and the enrolled peer secret have 256 bits of randomness.
// Derive a separate key for TLS so the credential itself is never sent to prove the listener's identity.
func standbyTLSSeed(credential string) ([]byte, error) {
	return hkdf.Key(sha256.New, []byte(credential), nil, "gocker/standby/tls/v1", ed25519.SeedSize)
}

func standbyClientTLS(credential string) (*tls.Config, error) {
	seed, err := standbyTLSSeed(credential)
	if err != nil {
		return nil, err
	}
	want := ed25519.NewKeyFromSeed(seed).Public().(ed25519.PublicKey)
	return &tls.Config{
		MinVersion: tls.VersionTLS13,
		// Use the credential-derived public key as the trust anchor in place of system CAs and DNS names.
		InsecureSkipVerify: true,
		VerifyConnection: func(cs tls.ConnectionState) error {
			if len(cs.PeerCertificates) != 0 {
				if got, ok := cs.PeerCertificates[0].PublicKey.(ed25519.PublicKey); ok && bytes.Equal(got, want) {
					return nil
				}
			}
			return errStandbyIdentity
		},
	}, nil
}

func standbyServerTLS(seed []byte) (*tls.Config, error) {
	if len(seed) != ed25519.SeedSize {
		return nil, errors.New("invalid standby TLS seed")
	}
	key := ed25519.NewKeyFromSeed(seed)
	now := time.Now()
	cert := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: now.Add(-time.Hour), NotAfter: now.AddDate(10, 0, 0), IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)}}
	der, err := x509.CreateCertificate(rand.Reader, cert, cert, key.Public(), key)
	if err != nil {
		return nil, err
	}
	return &tls.Config{
		MinVersion:   tls.VersionTLS13,
		Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}},
	}, nil
}

// StandbyTLS serves enrollment before setup, or recognizes the old panel after takeover.
func (s *Service) StandbyTLS(ctx context.Context, setupToken string) (*tls.Config, error) {
	if setupToken != "" {
		seed, err := standbyTLSSeed(setupToken)
		if err != nil {
			return nil, err
		}
		return standbyServerTLS(seed)
	}
	var r replaced
	if _, err := s.st.Setting(ctx, settingReplaced, &r); err != nil || len(r.TLSSeed) == 0 {
		return nil, err
	}
	return standbyServerTLS(r.TLSSeed)
}

func (w *Watch) StandbyTLS() (*tls.Config, error) {
	seed, err := standbyTLSSeed(w.k.Secret)
	if err != nil {
		return nil, err
	}
	return standbyServerTLS(seed)
}
