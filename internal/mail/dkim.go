package mail

import (
	"context"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"slices"
	"strings"
	"sync"

	"github.com/boracomet/gocker/internal/core"
)

// Names (selectors) that many mail services use. DKIM records cannot be listed, only asked for by name.
var selectors = []string{"google", "selector1", "selector2", "default", "mail", "dkim", "k1", "s1", "s2", "zoho", "brevo1", "brevo2", "resend", "smtp"}

type keyState int

const (
	keyNone    keyState = iota // no key here at all
	keyGood                    //
	keyRevoked                 // an empty p= takes a key back
	keyBroken                  // cut off or changed while it was copied
	keyShort                   // receivers must not trust RSA keys under 1024 bits (RFC 8301)
	keyTwice                   // more than one record: which one counts is undefined (RFC 6376 3.6.2.2)
	keyUnasked                 // the name server did not answer
)

// readKey judges the records of one selector.
func readKey(records []string) keyState {
	i := slices.IndexFunc(records, func(r string) bool { _, ok := tag(r, "p"); return ok })
	switch {
	case i < 0:
		return keyNone
	case len(records) > 1:
		return keyTwice
	}
	p, _ := tag(records[i], "p")
	p = strings.TrimRight(strings.Join(strings.Fields(p), ""), "=")
	if p == "" {
		return keyRevoked
	}
	der, err := base64.RawStdEncoding.DecodeString(p)
	if err != nil {
		return keyBroken
	}
	if v, ok := tag(records[i], "v"); ok && v != "DKIM1" {
		return keyBroken
	}
	switch kind, _ := tag(records[i], "k"); strings.ToLower(kind) {
	case "ed25519": // RFC 8463: the bare 32 bytes
		if len(der) != 32 {
			return keyBroken
		}
	case "", "rsa":
		// The RFC and practice differ about the wrapping, so receivers take both.
		key, err := x509.ParsePKCS1PublicKey(der)
		if err != nil {
			wrapped, err := x509.ParsePKIXPublicKey(der)
			if key, _ = wrapped.(*rsa.PublicKey); err != nil || key == nil {
				return keyBroken
			}
		}
		if key.N.BitLen() < 1024 {
			return keyShort
		}
	default:
		return keyBroken
	}
	return keyGood
}

func (s *Service) checkDKIM(ctx context.Context, domain, selector string) dnsCheck {
	d := result("dkim", core.T("Signature (DKIM)", "İmza (DKIM)"))
	from := providerOf(s.cfg.Load().Host)
	// own are the names that count for the mail Gocker sends; any other key proves nothing about it.
	own, names := from.dkim, slices.Clone(selectors)
	if selector != "" {
		own, names = []string{selector}, nil
	} else if from.name == "" {
		own = names
	}
	for _, n := range own {
		if !slices.Contains(names, n) {
			names = append(names, n)
		}
	}
	states := make([]keyState, len(names))
	records := make([][]string, len(names))
	var wg sync.WaitGroup
	for i, name := range names {
		wg.Go(func() {
			found, err := s.txt(ctx, name+"._domainkey."+domain, "")
			if records[i], states[i] = found, readKey(found); err != nil {
				states[i] = keyUnasked
			}
		})
	}
	wg.Wait()
	// first returns the best known name in a state: one that counts, or any.
	first := func(anyName bool, want ...keyState) (string, keyState, bool) {
		for i, name := range names {
			if slices.Contains(want, states[i]) && (anyName || slices.Contains(own, name)) {
				return name, states[i], true
			}
		}
		return "", keyNone, false
	}
	for i, name := range names {
		if states[i] != keyNone && states[i] != keyRevoked {
			for _, r := range shown(records[i]) {
				d.Found = append(d.Found, name+": "+r)
			}
		}
	}
	if _, _, ok := first(false, keyGood); ok {
		return d.set(dnsOK, core.T("Your domain has a signing key, so receivers can check that mail really comes from you.",
			"Alan adınızda bir imza anahtarı var; alıcılar iletinin gerçekten sizden geldiğini doğrulayabilir."))
	}
	if name, state, ok := first(false, keyBroken, keyShort, keyTwice); ok {
		return d.set(dnsBad, keyProblem(name, state))
	}
	if _, _, ok := first(true, keyUnasked); ok {
		return d.unknown()
	}
	if name, _, ok := first(true, keyGood); ok {
		return d.set(dnsWarn, core.Tf("We found a signing key named %[1]s, but Gocker sends through %[2]s, and we cannot tell that this key belongs to it. Open the domain settings of %[2]s, turn DKIM on there and add the record it shows.",
			"%[1]s adlı bir imza anahtarı bulduk, ama Gocker e-postayı %[2]s üzerinden gönderiyor ve bu anahtarın ona ait olup olmadığını bilemiyoruz. %[2]s alan adı ayarlarını açın, DKIM'i etkinleştirin ve gösterdiği kaydı ekleyin.", name, from.name))
	}
	if name, state, ok := first(true, keyBroken, keyShort, keyTwice); ok {
		return d.set(dnsBad, keyProblem(name, state))
	}
	if selector != "" {
		return d.set(dnsBad, core.Tf("There is no usable DKIM key under the name %[1]s. Copy the record your mail provider shows and add it to your domain.",
			"%[1]s adıyla kullanılabilir bir DKIM anahtarı yok. E-posta sağlayıcınızın gösterdiği kaydı kopyalayıp alan adınıza ekleyin.", selector))
	}
	if _, _, ok := first(true, keyRevoked); ok {
		return d.set(dnsWarn, core.T("We found only a withdrawn signing key. Turn DKIM on at your mail provider and add the record it shows.",
			"Yalnızca iptal edilmiş bir imza anahtarı bulduk. E-posta sağlayıcınızda DKIM'i açıp gösterdiği kaydı ekleyin."))
	}
	return d.set(dnsWarn, core.T("We tried the common key names and found none. That does not prove it is missing: look up the DKIM selector at your mail provider, or turn DKIM on there.",
		"Yaygın anahtar adlarını denedik ve bulamadık. Bu, eksik olduğunu kanıtlamaz: DKIM seçicisini e-posta sağlayıcınızdan öğrenin ya da orada DKIM'i açın."))
}

func keyProblem(name string, state keyState) core.Text {
	switch state {
	case keyTwice:
		return core.Tf("There is more than one record under %[1]s._domainkey, so receivers cannot use the key. Keep only one. A long key must be a single record, even if your DNS page splits it into several quoted parts.",
			"%[1]s._domainkey altında birden fazla kayıt var, bu yüzden alıcılar anahtarı kullanamaz. Yalnızca birini bırakın. DNS sayfanız uzun anahtarı tırnaklı parçalara bölse bile anahtar tek bir kayıt olmalı.", name)
	case keyShort:
		return core.Tf("The signing key %[1]s is too short, so receivers ignore it. Create a new one with 2048 bits at your mail provider.",
			"%[1]s adlı imza anahtarı çok kısa, bu yüzden alıcılar onu yok sayar. E-posta sağlayıcınızda 2048 bitlik yeni bir anahtar oluşturun.", name)
	}
	return core.Tf("The signing key %[1]s is incomplete or damaged; often its end was lost while copying. Copy the whole record from your mail provider again.",
		"%[1]s adlı imza anahtarı eksik ya da bozuk; çoğu zaman kopyalarken sonu kesilir. Kaydın tamamını e-posta sağlayıcınızdan yeniden kopyalayın.", name)
}
