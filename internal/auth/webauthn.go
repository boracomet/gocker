package auth

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/x509"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"net/netip"
	"net/url"
	"strings"
)

// The part of WebAuthn (https://www.w3.org/TR/webauthn-3/, sections 7.1 and 7.2) that a second step needs. The panel
// does not ask who built the device ("attestation"), so the browser may hand over the public key in a form that Go
// reads by itself, and nothing here has to understand CBOR.

const (
	flagPresent    = 1 << 0 // somebody touched the device
	flagVerified   = 1 << 2 // and the device knows them: fingerprint, face or PIN
	flagCredential = 1 << 6 // the answer carries a new key

	maxCredentialID = 1023 // bytes, from the standard
)

var (
	webText = base64.RawURLEncoding

	errProof = errors.New("the answer of the device does not fit")
)

// proof is what the browser sends after the person used their fingerprint. All parts are base64url.
type proof struct {
	ID         string `json:"id"`
	ClientData string `json:"clientData"`
	AuthData   string `json:"authData"`
	Signature  string `json:"signature,omitempty"` // when signing in
	PublicKey  string `json:"publicKey,omitempty"` // when adding a key
}

// question is what a proof must be the answer to.
type question struct {
	challenge string // base64url
	host      string // the name of the panel, with its port when it has one
}

// keyHost is the name a key belongs to. Browsers never offer a key under another name. "" means that they allow none
// here: an address made of numbers cannot have keys.
func keyHost(host string) string {
	u, err := url.Parse("//" + host)
	if err != nil {
		return ""
	}
	name := strings.ToLower(u.Hostname())
	if _, err := netip.ParseAddr(name); err == nil {
		return ""
	}
	return name
}

// answers checks that the browser answered this very question, on a page of this panel.
func (p proof) answers(q question, kind string) (clientData []byte, ok bool) {
	raw, err := webText.DecodeString(p.ClientData)
	if err != nil {
		return nil, false
	}
	var in struct {
		Type        string `json:"type"`
		Challenge   string `json:"challenge"`
		Origin      string `json:"origin"`
		CrossOrigin bool   `json:"crossOrigin"`
	}
	if json.Unmarshal(raw, &in) != nil || in.Type != kind || in.CrossOrigin ||
		subtle.ConstantTimeCompare([]byte(in.Challenge), []byte(q.challenge)) != 1 {
		return nil, false
	}
	// The port counts too: another program on this machine may have a page under the same name.
	o, err := url.Parse(in.Origin)
	return raw, err == nil && strings.EqualFold(o.Host, q.host) && (o.Scheme == "https" || o.Scheme == "http" && keyHost(q.host) == "localhost")
}

// authData reads what the device itself says. rest is what follows the fixed part.
func (p proof) authData(q question) (raw []byte, flags byte, count uint32, rest []byte, ok bool) {
	raw, err := webText.DecodeString(p.AuthData)
	if err != nil || len(raw) < 37 {
		return nil, 0, 0, nil, false
	}
	name := sha256.Sum256([]byte(keyHost(q.host)))
	flags = raw[32]
	ok = subtle.ConstantTimeCompare(raw[:32], name[:]) == 1 && flags&flagPresent != 0 && flags&flagVerified != 0
	return raw, flags, binary.BigEndian.Uint32(raw[33:37]), raw[37:], ok
}

// newKey checks the answer to "make a key" and returns the public key.
func (p proof) newKey(q question) (publicKey []byte, count uint32, err error) {
	if _, ok := p.answers(q, "webauthn.create"); !ok {
		return nil, 0, errProof
	}
	_, flags, count, rest, ok := p.authData(q)
	if !ok || flags&flagCredential == 0 || len(rest) < 18 {
		return nil, 0, errProof
	}
	id, err := webText.DecodeString(p.ID)
	n := int(binary.BigEndian.Uint16(rest[16:18])) // after 16 bytes that name the model of the device
	if err != nil || n == 0 || n > maxCredentialID || len(rest) < 18+n || string(rest[18:18+n]) != string(id) {
		return nil, 0, errProof
	}
	der, err := webText.DecodeString(p.PublicKey)
	if err != nil {
		return nil, 0, errProof
	}
	if _, err := readKey(der); err != nil {
		return nil, 0, err
	}
	return der, count, nil
}

// signedBy checks the answer to "show that you have the key" and returns how often the key was used.
func (p proof) signedBy(publicKey []byte, q question) (count uint32, err error) {
	client, ok := p.answers(q, "webauthn.get")
	if !ok {
		return 0, errProof
	}
	raw, _, count, _, ok := p.authData(q)
	if !ok {
		return 0, errProof
	}
	key, err := readKey(publicKey)
	if err != nil {
		return 0, err
	}
	sig, err := webText.DecodeString(p.Signature)
	if err != nil {
		return 0, errProof
	}
	clientSum := sha256.Sum256(client)
	sum := sha256.Sum256(append(raw, clientSum[:]...))
	switch k := key.(type) {
	case *ecdsa.PublicKey:
		ok = ecdsa.VerifyASN1(k, sum[:], sig)
	case *rsa.PublicKey:
		ok = rsa.VerifyPKCS1v15(k, crypto.SHA256, sum[:], sig) == nil
	default:
		ok = false
	}
	if !ok {
		return 0, errProof
	}
	return count, nil
}

// readKey accepts the two kinds the panel asks for: ES256, and RS256 for older Windows machines.
func readKey(der []byte) (any, error) {
	key, err := x509.ParsePKIXPublicKey(der)
	if err != nil {
		return nil, errProof
	}
	switch k := key.(type) {
	case *ecdsa.PublicKey:
		if k.Curve == elliptic.P256() {
			return k, nil
		}
	case *rsa.PublicKey:
		if n := k.N.BitLen(); n >= 2048 && n <= 8192 {
			return k, nil
		}
	}
	return nil, errProof
}
