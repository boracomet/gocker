package mail

import (
	"context"
	"slices"
	"strconv"
	"strings"

	"github.com/boracomet/gocker/internal/core"
)

// Second-level names that registries sell domains under, such as com.tr and co.uk. The complete public
// list has thousands of entries; these cover what people are likely to have.
var (
	registryWords   = []string{"com", "co", "org", "net", "gov", "edu", "ac", "mil"}
	registryWordsOf = map[string][]string{
		"tr": {"gen", "web", "bel", "pol", "av", "dr", "k12", "name", "info", "biz", "tel", "tv", "bbs", "kep", "tsk"},
		"uk": {"ltd", "plc", "me", "sch", "nhs", "police"},
		"jp": {"ne", "or", "go", "ad", "ed", "gr", "lg"}, "kr": {"or", "ne", "re", "go", "pe"},
		"au": {"id", "asn"}, "nz": {"geek", "gen", "govt", "school"}, "za": {"law", "nom", "web"},
		"in": {"firm", "gen", "ind", "nic"}, "id": {"go", "or", "web", "sch", "my"}, "th": {"or", "go", "in"},
		"at": {"or", "gv"}, "fr": {"gouv", "asso"}, "es": {"gob", "nom"}, "il": {"muni", "k12"}, "cy": {"ltd"},
		"mx": {"gob"}, "ar": {"gob"}, "br": {"adv", "art", "blog", "eco", "eng", "ind", "med"},
	}
)

// registryName reports whether domains are sold under this name, so its records are nobody's own.
func registryName(name string) bool {
	word, top, ok := strings.Cut(name, ".")
	if !ok {
		return true // com, tr, dev
	}
	return len(top) == 2 && (slices.Contains(registryWords, word) || slices.Contains(registryWordsOf[top], word))
}

func (s *Service) checkDMARC(ctx context.Context, domain string) dnsCheck {
	d := result("dmarc", core.T("Fake mail protection (DMARC)", "Sahte posta koruması (DMARC)"))
	var found []string
	at := domain
	// A subdomain without its own record follows the one of the domain above it.
	for name := domain; len(found) == 0 && (name == domain || !registryName(name)); _, name, _ = strings.Cut(name, ".") {
		var err error
		if found, err = s.txt(ctx, "_dmarc."+name, "v=DMARC1"); err != nil {
			return d.unknown()
		}
		at = name
	}
	if len(found) == 0 {
		d.Suggestion = &record{"TXT", "_dmarc." + domain, "v=DMARC1; p=none; rua=mailto:postmaster@" + domain}
		return d.set(dnsWarn, core.T("DMARC tells receivers what to do with fake mail in your name. It is missing, and large providers expect it. Start with this record.",
			"DMARC, alıcılara adınıza gönderilen sahte iletilerle ne yapacaklarını söyler. Eksik ve büyük sağlayıcılar bunu bekliyor. Bu kayıtla başlayın."))
	}
	d.Found = shown(found)
	if len(found) > 1 {
		return d.set(dnsBad, core.T("There is more than one DMARC record, so receivers ignore them. Keep only one.",
			"Birden fazla DMARC kaydı var, alıcılar hepsini yok sayar. Yalnızca birini bırakın."))
	}
	rule := "p"
	policy, _ := tag(found[0], rule)
	if sub, ok := tag(found[0], "sp"); ok && at != domain {
		rule, policy = "sp", sub // the rule for everything below that domain
	}
	share := 100
	if raw, ok := tag(found[0], "pct"); ok {
		if n, err := strconv.Atoi(raw); err == nil && n >= 0 && n <= 100 {
			share = n
		}
	}
	switch strings.ToLower(policy) {
	case "quarantine", "reject":
		switch share {
		case 100:
			return d.set(dnsOK, core.T("Fake mail in your name is held back.", "Adınıza gönderilen sahte iletiler engelleniyor."))
		case 0:
			return d.set(dnsOK, core.T("DMARC is on and only watching, because pct=0 switches its rule off. Once your own mail passes reliably, remove pct=0.",
				"DMARC açık ama yalnızca izliyor, çünkü pct=0 kuralı devre dışı bırakıyor. Kendi iletileriniz sorunsuz geçtiğinde pct=0 bölümünü silin."))
		}
		return d.set(dnsOK, core.Tf("Only %[1]d of 100 fake mails in your name are held back, because the record says pct=%[1]d. Once your own mail passes reliably, remove that part.",
			"Adınıza gönderilen her 100 sahte iletiden yalnızca %[1]d tanesi engelleniyor, çünkü kayıtta pct=%[1]d yazıyor. Kendi iletileriniz sorunsuz geçtiğinde bu bölümü silin.", share))
	case "none":
		return d.set(dnsOK, core.Tf("DMARC is on and only watching: fake mail still arrives. Once your own mail passes reliably, change %[1]s=none to %[1]s=quarantine in the record of %[2]s.",
			"DMARC açık ama yalnızca izliyor: sahte iletiler hâlâ ulaşıyor. Kendi iletileriniz sorunsuz geçtiğinde %[2]s kaydında %[1]s=none yerine %[1]s=quarantine yazın.", rule, at))
	}
	return d.set(dnsBad, core.T("The record has no valid policy. It needs p=none, p=quarantine or p=reject.",
		"Kayıtta geçerli bir kural yok. p=none, p=quarantine ya da p=reject olmalı."))
}
