package core

import (
	"encoding/base64"
	"strings"
)

// Authority is who gives out certificates by RFC 8555; without a URL it is Let's Encrypt.
type Authority struct {
	URL   string // of its directory
	KeyID string // of an account there that it ties ours to (External Account Binding), "" when it asks for none
	Key   string // the secret that belongs to KeyID
	Root  string // as PEM: what its own address is certified with, when this machine does not know that
}

// MACKey reads the secret of an account. Authorities show it in base64url, some with the letters or the end of base64.
func MACKey(s string) ([]byte, error) { return base64.RawURLEncoding.DecodeString(PlainMAC(s)) }

// PlainMAC writes such a secret in the one form that every program understands.
func PlainMAC(s string) string {
	return strings.NewReplacer("+", "-", "/", "_", "=", "").Replace(strings.TrimSpace(s))
}

// KeptCert is a certificate that people brought along, with its key, both as PEM.
type KeptCert struct{ Chain, Key string }
