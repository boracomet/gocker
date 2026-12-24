package movein

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"testing"
	"time"
)

func certFor(t *testing.T, days int, hosts ...string) (chain, key []byte) {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	c := x509.Certificate{SerialNumber: big.NewInt(int64(days)), Subject: pkix.Name{CommonName: hosts[0]}, DNSNames: hosts, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().AddDate(0, 0, days)}
	der, err := x509.CreateCertificate(rand.Reader, &c, &c, &k.PublicKey, k)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := x509.MarshalECPrivateKey(k)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: raw})
}

func TestCertificates(t *testing.T) {
	entry := func(main string, sans []string, chain, key []byte) map[string]any {
		return map[string]any{"domain": map[string]any{"main": main, "sans": sans}, "certificate": base64.StdEncoding.EncodeToString(chain), "key": base64.StdEncoding.EncodeToString(key), "Store": "default"}
	}
	shop, shopKey := certFor(t, 60, "shop.example.com", "www.shop.example.com")
	older, olderKey := certFor(t, 5, "shop.example.com")
	wild, wildKey := certFor(t, 60, "*.example.org")
	file, _ := json.Marshal(map[string]any{
		"letsencrypt": map[string]any{"Account": map[string]any{"Email": "a@example.com"}, "Certificates": []any{
			entry("shop.example.com", []string{"www.shop.example.com"}, shop, shopKey),
			entry("shop.example.com", nil, older, olderKey),
			entry("mixed.example.com", nil, shop, olderKey),
			map[string]any{"domain": map[string]any{"main": "broken.example.com"}, "certificate": "%%", "key": ""},
		}},
		"dns":   map[string]any{"Certificates": []any{entry("*.example.org", nil, wild, wildKey)}},
		"empty": map[string]any{"Certificates": nil},
	})
	got := Certificates(file)
	if len(got) != 3 {
		t.Fatalf("got %d names", len(got))
	}
	for _, host := range []string{"shop.example.com", "www.shop.example.com", "*.example.org"} {
		c, err := tls.X509KeyPair(got[host], got[host])
		if err != nil {
			t.Fatalf("%s: %v", host, err)
		}
		if time.Until(c.Leaf.NotAfter) < 50*24*time.Hour {
			t.Errorf("%s has the older one", host)
		}
	}

	old, _ := json.Marshal(map[string]any{"Account": map[string]any{}, "Certificates": []any{map[string]any{
		"Domain": map[string]any{"Main": "shop.example.com", "SANs": nil}, "Certificate": base64.StdEncoding.EncodeToString(shop), "Key": base64.StdEncoding.EncodeToString(shopKey)}}})
	if got := Certificates(old); got["shop.example.com"] == nil {
		t.Error("the older form of the file is not read")
	}
	for _, bad := range []string{"", "[]", "{", `{"a":1}`} {
		if got := Certificates([]byte(bad)); len(got) != 0 {
			t.Errorf("%q gives %d", bad, len(got))
		}
	}
}
