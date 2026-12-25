package certs

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"slices"
	"strings"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

const longest = 64 << 10 // of a pasted text

var (
	errNoCert = core.Bad("certificate", "bad_certificate", core.T(
		"This is not a certificate as text. It begins with “-----BEGIN CERTIFICATE-----”; copy the whole file.",
		"Bu, metin biçiminde bir sertifika değil. “-----BEGIN CERTIFICATE-----” ile başlar; dosyanın tamamını kopyalayın."))
	errNoKey = core.Bad("key", "bad_key", core.T(
		"This is not a private key as text. It begins with “-----BEGIN PRIVATE KEY-----” or a similar line; copy the whole file.",
		"Bu, metin biçiminde bir özel anahtar değil. “-----BEGIN PRIVATE KEY-----” ya da benzer bir satırla başlar; dosyanın tamamını kopyalayın."))
	errLocked = core.Bad("key", "key_locked", core.T(
		"This key is protected with a password. Take the password away first, for example with: openssl pkey -in key.pem -out open.pem",
		"Bu anahtar parolayla korunuyor. Önce parolayı kaldırın, örneğin şu komutla: openssl pkey -in key.pem -out open.pem"))
	errPair = core.Bad("key", "key_mismatch", core.T(
		"This key does not belong to the certificate. Take the key that was made together with it.",
		"Bu anahtar sertifikaya ait değil. Sertifikayla birlikte oluşturulan anahtarı alın."))
	errNoNames = core.Bad("certificate", "no_names", core.T(
		"This certificate is not made for a domain: no name is in it.",
		"Bu sertifika bir alan adı için yapılmamış: içinde hiç ad yok."))
	errEnded = core.Bad("certificate", "certificate_ended", core.T(
		"This certificate has already ended. Take the newer one.",
		"Bu sertifikanın süresi zaten dolmuş. Daha yenisini alın."))
)

func pairOf(p core.KeptCert) (*tls.Certificate, error) {
	c, err := tls.X509KeyPair([]byte(p.Chain), []byte(p.Key))
	if err != nil {
		return nil, err
	}
	if c.Leaf == nil {
		c.Leaf, err = x509.ParseCertificate(c.Certificate[0])
	}
	return &c, err
}

// read takes what people pasted: any order, any text in between, and the key may stand in the first field too.
func read(cert, key string, now time.Time) (core.KeptCert, *tls.Certificate, error) {
	var none core.KeptCert
	if len(cert) > longest {
		return none, nil, errNoCert
	}
	if len(key) > longest {
		return none, nil, errNoKey
	}
	var chain [][]byte
	var secret *pem.Block
	for rest := []byte(cert + "\n" + key); ; {
		var b *pem.Block
		if b, rest = pem.Decode(rest); b == nil {
			break
		}
		switch {
		case b.Type == "CERTIFICATE":
			chain = append(chain, pem.EncodeToMemory(&pem.Block{Type: b.Type, Bytes: b.Bytes}))
		case b.Type == "ENCRYPTED PRIVATE KEY" || b.Headers["DEK-Info"] != "":
			return none, nil, errLocked
		case strings.HasSuffix(b.Type, "PRIVATE KEY"):
			secret = b
		}
	}
	switch {
	case len(chain) == 0:
		return none, nil, errNoCert
	case secret == nil:
		return none, nil, errNoKey
	}
	p := core.KeptCert{Key: string(pem.EncodeToMemory(&pem.Block{Type: secret.Type, Bytes: secret.Bytes}))}
	for i, first := range chain { // the one that belongs to the key has to stand first
		c, err := pairOf(core.KeptCert{Chain: string(first), Key: p.Key})
		if err != nil {
			continue
		}
		p.Chain = string(bytes.Join(append([][]byte{first}, slices.Delete(slices.Clone(chain), i, i+1)...), nil))
		if c, err = pairOf(p); err != nil {
			return none, nil, errNoCert.With(err)
		}
		switch {
		case len(c.Leaf.DNSNames) == 0:
			return none, nil, errNoNames
		case !now.Before(c.Leaf.NotAfter):
			return none, nil, errEnded
		case now.Add(time.Hour).Before(c.Leaf.NotBefore):
			return none, nil, core.Bad("certificate", "certificate_early", core.Tf(
				"This certificate only begins on %s. Add it then.", "Bu sertifika ancak %s tarihinde başlıyor. O zaman ekleyin.", c.Leaf.NotBefore.UTC().Format(time.DateOnly)))
		}
		return p, c, nil
	}
	if _, err := x509.ParseCertificate(decode(chain[0])); err != nil {
		return none, nil, errNoCert.With(err)
	}
	return none, nil, errPair
}

func decode(text []byte) []byte {
	b, _ := pem.Decode(text)
	return b.Bytes
}

// namesOf lists the names a certificate is made for, in one form and order.
func namesOf(c *x509.Certificate) []string {
	var out []string
	for _, n := range c.DNSNames {
		out = append(out, strings.ToLower(strings.TrimSuffix(n, ".")))
	}
	slices.Sort(out)
	return slices.Compact(out)
}
