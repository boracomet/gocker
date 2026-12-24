package movein

import (
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"slices"
	"strings"
	"time"
)

// theirCert is a certificate in the file of Traefik. Its older versions write the names in another case, which Go reads too.
type theirCert struct {
	Domain struct {
		Main string
		Sans []string
	}
	Certificate, Key string // base64 of PEM
}

// Certificates reads the file in which Traefik keeps its certificates. It returns the key and the chain as PEM for
// every name. What is broken is left out: a new one is asked for then.
func Certificates(acme []byte) map[string][]byte {
	out, until := map[string][]byte{}, map[string]time.Time{}
	var file map[string]json.RawMessage
	if json.Unmarshal(acme, &file) != nil {
		return out
	}
	add := func(c theirCert) {
		chain, err := base64.StdEncoding.DecodeString(c.Certificate)
		if err != nil {
			return
		}
		key, err := base64.StdEncoding.DecodeString(c.Key)
		if err != nil {
			return
		}
		pair, err := tls.X509KeyPair(chain, key)
		if err != nil || pair.Leaf == nil {
			return
		}
		data := append(tidyPEM(key), tidyPEM(chain)...)
		for _, host := range slices.Concat([]string{c.Domain.Main}, c.Domain.Sans, pair.Leaf.DNSNames) {
			host = strings.ToLower(strings.TrimSuffix(host, "."))
			probe := strings.Replace(host, "*", "any", 1)
			if host == "" || pair.Leaf.VerifyHostname(probe) != nil || !pair.Leaf.NotAfter.After(until[host]) {
				continue
			}
			out[host], until[host] = data, pair.Leaf.NotAfter
		}
	}
	for name, raw := range file {
		var all []theirCert
		if strings.EqualFold(name, "certificates") { // before every resolver had a part of its own
			_ = json.Unmarshal(raw, &all)
		} else {
			var resolver struct{ Certificates []theirCert }
			_ = json.Unmarshal(raw, &resolver)
			all = resolver.Certificates
		}
		for _, c := range all {
			add(c)
		}
	}
	return out
}

// tidyPEM writes the blocks again, so that nothing stands between them.
func tidyPEM(data []byte) (out []byte) {
	for {
		var b *pem.Block
		if b, data = pem.Decode(data); b == nil {
			return out
		}
		out = append(out, pem.EncodeToMemory(b)...)
	}
}
