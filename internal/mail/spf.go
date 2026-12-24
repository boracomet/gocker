package mail

import (
	"context"
	"net/netip"
	"slices"
	"strconv"
	"strings"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/lazyre"
)

// maxLookups is how many names receivers look up for one SPF record before they reject it (RFC 7208 4.6.4).
const maxLookups = 10

// spfTerm is one word of an SPF record, for example "~all" or "include:_spf.example.com".
type spfTerm struct {
	raw       string
	qualifier byte   // + - ~ ?, + when nothing is written
	name      string // lower case
	value     string // what follows ":" or "="
}

var (
	spfName     = lazyre.New(`^[a-z][a-z0-9_.-]*$`)
	spfTarget   = lazyre.New(`^[a-z0-9._%{}+/=-]+\.[a-z0-9%{}-]+\.?$`) // a domain, maybe with macros
	spfNetworks = lazyre.New(`(/\d{1,2})?(//\d{1,3})?$`)
)

// parseSPF splits a record into terms. wrong is the first word receivers cannot read.
func parseSPF(record string) (terms []spfTerm, wrong string) {
	redirects := 0
	for _, raw := range strings.Fields(record)[1:] {
		t := spfTerm{raw: raw, qualifier: '+', name: strings.ToLower(raw)}
		if i := strings.IndexAny(t.name, "=:/"); i > 0 && t.name[i] == '=' {
			t.name, t.value = t.name[:i], t.name[i+1:]
			if t.name == "redirect" {
				redirects++
			}
			if !spfName.MatchString(t.name) || (t.name == "redirect" || t.name == "exp") && !spfTarget.MatchString(t.value) || redirects > 1 {
				return nil, raw
			}
			t.name += "=" // a modifier, never confused with a mechanism
			terms = append(terms, t)
			continue
		}
		if strings.IndexByte("+-~?", t.name[0]) >= 0 {
			t.qualifier, t.name = t.name[0], t.name[1:]
		}
		if !t.mechanism() {
			return nil, raw
		}
		terms = append(terms, t)
	}
	return terms, ""
}

// mechanism splits name and value and reports whether they follow RFC 7208 section 5.
func (t *spfTerm) mechanism() bool {
	word, colon := t.name, false
	if i := strings.IndexAny(word, ":/"); i >= 0 {
		t.name, t.value, colon = word[:i], strings.TrimPrefix(word[i:], ":"), word[i] == ':'
	}
	switch t.name {
	case "all":
		return word == "all"
	case "include", "exists":
		return spfTarget.MatchString(t.value) && colon
	case "ptr":
		return !colon && t.value == "" || colon && spfTarget.MatchString(t.value)
	case "a", "mx":
		// An optional domain, then optional network sizes: a, a/24, a:example.com//64
		target := strings.TrimSuffix(t.value, spfNetworks.FindString(t.value))
		return !colon && target == "" || colon && spfTarget.MatchString(target)
	case "ip4", "ip6":
		address, size, sized := strings.Cut(t.value, "/")
		ip, err := netip.ParseAddr(address)
		if err != nil || !colon || ip.Zone() != "" || ip.Is4() != (t.name == "ip4") {
			return false
		}
		bits, err := strconv.Atoi(size)
		return !sized || err == nil && bits >= 0 && bits <= ip.BitLen()
	}
	return false
}

// problem is why receivers cannot use a record; with unknown set we could not find out.
type problem struct {
	text    core.Text
	unknown bool
}

// spfWalk follows a record through its includes the way a receiver does.
type spfWalk struct {
	s       *Service
	lookups int
	reached []string // every name whose record takes part
	varies  bool     // a part is different for every mail (RFC 7208 macros), so it cannot be followed here
}

func (w *spfWalk) follow(ctx context.Context, domain string, terms []spfTerm) *problem {
	next := ""
	for _, t := range terms {
		switch t.name {
		case "all":
			return nil // receivers ignore everything after it, redirect= included
		case "include":
			if p := w.enter(ctx, t.value); p != nil {
				return p
			}
		case "a", "mx", "ptr", "exists":
			if p := w.count(); p != nil {
				return p
			}
		case "redirect=":
			next = t.value
		}
	}
	if next == "" {
		return nil
	}
	return w.enter(ctx, next)
}

func (w *spfWalk) count() *problem {
	if w.lookups++; w.lookups <= maxLookups {
		return nil
	}
	return &problem{text: core.T("The record leads to more than 10 other names. Receivers stop there and treat the whole record as invalid. Remove the include: parts of services you no longer use.",
		"Kayıt 10'dan fazla başka ada yönlendiriyor. Alıcılar bu noktada durur ve kaydın tamamını geçersiz sayar. Artık kullanmadığınız servislerin include: bölümlerini silin.")}
}

func (w *spfWalk) enter(ctx context.Context, name string) *problem {
	if p := w.count(); p != nil {
		return p
	}
	if strings.Contains(name, "%") {
		w.varies = true
		return nil
	}
	name = strings.TrimSuffix(name, ".")
	w.reached = append(w.reached, name)
	found, err := w.s.spfRecords(ctx, name)
	switch {
	case err != nil:
		return &problem{unknown: true}
	case len(found) != 1:
		return &problem{text: core.Tf("The record points to %[1]s, but there is no single SPF record there, so receivers treat yours as invalid too. Check the name for typing mistakes, or remove that part.",
			"Kayıt %[1]s adına yönlendiriyor ama orada tek bir SPF kaydı yok; bu yüzden alıcılar sizin kaydınızı da geçersiz sayar. Adda yazım hatası olup olmadığını kontrol edin ya da o bölümü silin.", name)}
	}
	terms, wrong := parseSPF(found[0])
	if wrong != "" {
		return unreadable(wrong, name)
	}
	return w.follow(ctx, name, terms)
}

func unreadable(word, domain string) *problem {
	return &problem{text: core.Tf("Receivers cannot read the part “%[1]s” in the SPF record of %[2]s, so the whole record is invalid. Check it for a missing or extra space, comma or name.",
		"Alıcılar %[2]s alan adının SPF kaydındaki “%[1]s” bölümünü okuyamıyor, bu yüzden kaydın tamamı geçersiz. Eksik ya da fazla bir boşluk, virgül veya ad olup olmadığını kontrol edin.", word[:min(len(word), 100)], domain)}
}

func (s *Service) spfRecords(ctx context.Context, name string) ([]string, error) {
	found, err := s.txt(ctx, name, "v=spf1")
	// "v=spf10" is not an SPF record.
	return slices.DeleteFunc(found, func(r string) bool { return len(r) > 6 && r[6] != ' ' }), err
}

// mendSPF builds a working record that keeps everybody who may send today and adds one include.
func mendSPF(terms []spfTerm, include string) string {
	out, end, redirect := []string{"v=spf1"}, "~all", ""
	for _, t := range terms {
		switch {
		case t.name == "all" && t.qualifier == '-':
			end = "-all"
		case t.name == "all":
		case t.name == "redirect=":
			redirect = t.raw
		case t.name == "include" && t.value == include:
			include = ""
			out = append(out, t.raw)
		default:
			out = append(out, t.raw)
		}
	}
	if include != "" {
		out = append(out, "include:"+include)
	}
	// redirect= only counts in a record without all.
	if redirect != "" && !slices.ContainsFunc(terms, func(t spfTerm) bool { return t.name == "all" }) {
		end = redirect
	} else if len(out) == 1 {
		out = append(out, "mx")
	}
	return strings.Join(append(out, end), " ")
}

func (s *Service) checkSPF(ctx context.Context, domain string) dnsCheck {
	d := result("spf", core.T("Who may send (SPF)", "Kimler gönderebilir (SPF)"))
	found, err := s.spfRecords(ctx, domain)
	if err != nil {
		return d.unknown()
	}
	d.Found = shown(found)
	from := providerOf(s.cfg.Load().Host)
	include := ""
	if len(from.spf) > 0 {
		include = from.spf[0]
	}
	if len(found) == 0 {
		d.Suggestion = &record{"TXT", domain, mendSPF(nil, include)}
		return d.set(dnsBad, core.T("SPF says which servers may send mail for your domain. It is missing, so your mail may land in spam. Add this record; if your provider shows its own, use that.",
			"SPF, alan adınız adına hangi sunucuların e-posta gönderebileceğini söyler. Eksik olduğu için iletileriniz istenmeyene düşebilir. Bu kaydı ekleyin; sağlayıcınız kendi kaydını gösteriyorsa onu kullanın."))
	}
	if len(found) > 1 {
		return d.set(dnsBad, core.T("There is more than one SPF record, which makes all of them invalid. Join them into a single record.",
			"Birden fazla SPF kaydı var; bu durumda hepsi geçersiz olur. Bunları tek bir kayıtta birleştirin."))
	}
	terms, wrong := parseSPF(found[0])
	if wrong != "" {
		return d.set(dnsBad, unreadable(wrong, domain).text)
	}
	return s.judgeSPF(ctx, d, domain, terms, from, include)
}

// judgeSPF looks at a record that can be read. A suggestion always contains the whole record, because a
// domain may have only one: people must replace theirs, not add a second.
func (s *Service) judgeSPF(ctx context.Context, d dnsCheck, domain string, terms []spfTerm, from provider, include string) dnsCheck {
	better := &record{"TXT", domain, mendSPF(terms, include)}
	end := slices.IndexFunc(terms, func(t spfTerm) bool { return t.name == "all" })
	if end >= 0 && terms[end].qualifier == '+' {
		d.Suggestion = better
		return d.set(dnsBad, core.T("This record lets every server in the world send mail as you. Replace it with the one below, which keeps the senders you already have. Do not add a second record.",
			"Bu kayıt dünyadaki her sunucunun sizin adınıza e-posta göndermesine izin veriyor. Onu, bugünkü göndericilerinizi koruyan aşağıdaki kayıtla değiştirin. İkinci bir kayıt eklemeyin."))
	}
	walk := spfWalk{s: s}
	if p := walk.follow(ctx, domain, terms); p != nil {
		if p.unknown {
			return d.set(dnsUnknown, core.T("The record leads to other names, and we could not look all of them up. Try again in a few minutes.",
				"Kayıt başka adlara yönlendiriyor ve hepsine bakamadık. Birkaç dakika sonra yeniden deneyin."))
		}
		return d.set(dnsBad, p.text)
	}
	counted := terms
	if end >= 0 {
		counted = terms[:end]
	}
	isSender := func(t spfTerm) bool { return !strings.HasSuffix(t.name, "=") }
	listed := slices.ContainsFunc(from.spf, func(name string) bool { return slices.Contains(walk.reached, name) })
	switch {
	case end >= 0 && terms[end].qualifier != '?' && !slices.ContainsFunc(counted, isSender):
		d.Suggestion = better
		return d.set(dnsBad, core.T("This record says that nobody may send mail for your domain, so your own mail is refused or lands in spam. Replace it with the one below. Do not add a second record.",
			"Bu kayıt, alan adınız adına kimsenin e-posta gönderemeyeceğini söylüyor; kendi iletileriniz de reddedilir ya da istenmeyene düşer. Onu aşağıdaki kayıtla değiştirin. İkinci bir kayıt eklemeyin."))
	case len(from.spf) > 0 && !listed && walk.varies:
		return d.set(dnsUnknown, core.Tf("A part of this record is different for every mail, so we cannot tell whether %[1]s may send. Ask the service that made the record.",
			"Bu kaydın bir bölümü her ileti için farklı, bu yüzden %[1]s üzerinden gönderime izin verilip verilmediğini bilemiyoruz. Kaydı oluşturan servise sorun.", from.name))
	case len(from.spf) > 0 && !listed:
		d.Suggestion = better
		return d.set(dnsWarn, core.Tf("Gocker sends through %[1]s, but this record does not name %[1]s. If this is the domain you send from, replace the record with the one below. Do not add a second record.",
			"Gocker, e-postayı %[1]s üzerinden gönderiyor ama bu kayıtta %[1]s yok. Gönderim yaptığınız alan adı buysa kaydı aşağıdakiyle değiştirin. İkinci bir kayıt eklemeyin.", from.name))
	case end < 0 && !slices.ContainsFunc(terms, func(t spfTerm) bool { return t.name == "redirect=" }), end >= 0 && terms[end].qualifier == '?':
		d.Suggestion = better
		return d.set(dnsWarn, core.T("The record does not say what to do with other senders. Replace it with the one below, which ends with ~all. Do not add a second record.",
			"Kayıt, diğer göndericiler için ne yapılacağını söylemiyor. Onu ~all ile biten aşağıdaki kayıtla değiştirin. İkinci bir kayıt eklemeyin."))
	case listed:
		return d.set(dnsOK, core.Tf("Your domain says who may send its mail, and %[1]s is on the list.", "Alan adınız kimlerin e-posta gönderebileceğini belirtiyor ve %[1]s listede.", from.name))
	}
	return d.set(dnsOK, core.T("Your domain says who may send its mail. If you changed your mail provider, check that it is listed.",
		"Alan adınız kimlerin e-posta gönderebileceğini belirtiyor. E-posta sağlayıcınızı değiştirdiyseniz listede olduğunu kontrol edin."))
}
