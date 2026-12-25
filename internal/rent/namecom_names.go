package rent

import (
	"context"
	"encoding/json"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/boracomet/gocker/internal/core"
)

const (
	namecomLeastTTL = 300  // seconds
	namecomPage     = 1000 // domains or records in one answer
	namecomMask     = "ANAME "
)

// namecomKind is Name.com, which only keeps names for us.
var namecomKind = &kind{
	ID: "namecom", Name: "Name.com", Base: "https://api.name.com", Make: "https://www.name.com/account/settings/api",
	Fields: []Field{
		{ID: "user", Label: core.T("User name", "Kullanıcı adı"), Help: core.T("The name you sign in to Name.com with.", "Name.com'da oturum açarken kullandığınız ad.")},
		{ID: "token", Label: core.T("Production token", "Production anahtarı"), Help: core.T("Not your password, and not the token for the test environment.", "Parolanız ya da test ortamının anahtarı değil."), Secret: true},
	},
	Steps: []core.Text{
		core.T("Sign in to Name.com, click the user icon at the top right and choose \"Settings\". Under \"Security\" click \"API Tokens\", then \"Create API Token\".", "Name.com'da oturum açın, sağ üstteki kullanıcı simgesine tıklayın ve \"Settings\" bölümünü seçin. \"Security\" altında \"API Tokens\", ardından \"Create API Token\" düğmesine tıklayın."),
		core.T("Accept the API Access Agreement, give the token a name and click \"Generate new token\". Copy the one for \"Production\". If the page asks for permissions, allow only reading domains and changing DNS records.", "API Access Agreement sözleşmesini kabul edin, anahtara bir ad verin ve \"Generate new token\" düğmesine tıklayın. \"Production\" için olanı kopyalayın. Sayfa izinleri (permissions) sorarsa yalnızca alan adlarını okumaya ve DNS kayıtlarını değiştirmeye izin verin."),
		core.T("If you sign in with two-step verification, open \"Security\" in the settings and switch on \"name.com API Access\" at the bottom. The verification itself stays on.", "İki adımlı doğrulama kullanıyorsanız ayarlarda \"Security\" bölümünü açın ve en alttaki \"name.com API Access\" seçeneğini açın. Doğrulamanın kendisi açık kalır."),
		core.T("If this machine always has the same public address, enter it at the bottom of the page with the tokens and click \"Whitelist IP\". Then the token is of no use to anybody elsewhere.", "Bu makinenin internetteki adresi hiç değişmiyorsa onu anahtarların bulunduğu sayfanın altına yazın ve \"Whitelist IP\" düğmesine tıklayın. Böylece anahtar başka bir yerde kimsenin işine yaramaz."),
	},
	Note: core.T(
		"Name.com does not say in public which permissions a token can have, and we know of no way to limit one to a single domain. Without limits it opens the whole account and can also buy domains, so keep it safe. Only domains that use Name.com's own name servers appear here.",
		"Name.com bir anahtara hangi izinlerin verilebildiğini açıkça yazmıyor; onu tek bir alan adıyla sınırlamanın bir yolunu da bilmiyoruz. Sınırsız bir anahtar hesabın tamamını açar ve alan adı da satın alabilir; bu yüzden onu iyi koruyun. Burada yalnızca Name.com'un kendi ad sunucularını kullanan alan adları görünür."),
	names: namecomNames,
}

// namecomShut covers all reasons at once, because Name.com answers the same for each of them.
var namecomShut = core.T(
	"Name.com does not let this key in. Check the user name and the production token. If you use two-step verification there, \"name.com API Access\" must be switched on under \"Security\" in the settings. If you allowed only certain IP addresses, the address of this machine must be among them. If you chose permissions for the token, it must be allowed to read domains and change DNS records.",
	"Name.com bu anahtarı kabul etmiyor. Kullanıcı adını ve Production anahtarını kontrol edin. Orada iki adımlı doğrulama kullanıyorsanız ayarlardaki \"Security\" bölümünde \"name.com API Access\" seçeneği açık olmalıdır. Yalnızca belirli IP adreslerine izin verdiyseniz bu makinenin adresi de aralarında olmalıdır. Anahtar için izin seçtiyseniz alan adlarını okumasına ve DNS kayıtlarını değiştirmesine izin verilmiş olmalıdır.")

func namecomNames(k key, base string, c *http.Client) (book, error) {
	return namecomBook{wire{name: "Name.com", base: base, http: c,
		sign: func(r *http.Request, _ []byte) error {
			r.SetBasicAuth(strings.TrimSpace(k["user"]), strings.TrimSpace(k["token"]))
			return nil
		},
		words: func(_ int, body []byte) (string, string) {
			var no struct{ Message, Details string }
			_ = json.Unmarshal(body, &no)
			if no.Details == "" {
				return "", no.Message
			}
			return no.Message, no.Details
		},
		means: func(status int, _, _ string) *core.Error {
			if status == http.StatusForbidden {
				return core.Conflict("key_rights", namecomShut)
			}
			return nil
		}}}, nil
}

type namecomBook struct{ wire }

func (b namecomBook) try(ctx context.Context) error {
	err := b.do(ctx, http.MethodGet, "/core/v1/domains", url.Values{"perPage": {"1"}, "includeRenewalPrice": {"false"}}, nil, nil)
	if no := refused(err); no.Status == http.StatusUnauthorized || no.Status == http.StatusForbidden {
		return core.Bad("key", "bad_key", namecomShut).With(&no)
	}
	return err
}

// zones leaves out domains that were only bought there: Name.com takes records for them too, but nobody would see them.
func (b namecomBook) zones(ctx context.Context) (all []string, err error) {
	for page := 1; page > 0; {
		var a struct {
			Domains []struct {
				DomainName  string
				Nameservers []string
			}
			NextPage int
		}
		q := namecomAt(page)
		q.Set("includeRenewalPrice", "false")
		if err := b.do(ctx, http.MethodGet, "/core/v1/domains", q, nil, &a); err != nil {
			return nil, err
		}
		for _, d := range a.Domains {
			if len(d.Nameservers) == 0 || slices.ContainsFunc(d.Nameservers, namecomServer) {
				all = append(all, strings.ToLower(strings.TrimSuffix(d.DomainName, ".")))
			}
		}
		page = namecomNext(page, a.NextPage)
	}
	return all, nil
}

func namecomServer(s string) bool {
	return strings.HasSuffix(strings.ToLower(strings.TrimSuffix(s, ".")), ".name.com")
}

func namecomAt(page int) url.Values {
	return url.Values{"perPage": {strconv.Itoa(namecomPage)}, "page": {strconv.Itoa(page)}}
}

// namecomNext returns 0 after the last page. The API names a next one only when there is one.
func namecomNext(page, next int) int {
	if next > page {
		return next
	}
	return 0
}

func namecomPath(zone string) string { return "/core/v1/domains/" + url.PathEscape(zone) + "/records" }

// records shows an ANAME as a CNAME: it leads the whole name somewhere just the same, and no address can stand beside
// it. Its id remembers what it really is.
func (b namecomBook) records(ctx context.Context, zone, name string) (out []record, err error) {
	for page := 1; page > 0; {
		var a struct {
			Records []struct {
				ID                 int64
				Host, Type, Answer string
				TTL                int
			}
			NextPage int
		}
		if err := b.do(ctx, http.MethodGet, namecomPath(zone), namecomAt(page), nil, &a); err != nil {
			return nil, err
		}
		for _, l := range a.Records {
			r := record{Type: l.Type, Name: namecomFull(zone, l.Host), Value: l.Answer, TTL: l.TTL, id: strconv.FormatInt(l.ID, 10)}
			if r.Type == "ANAME" {
				r.Type, r.id = "CNAME", namecomMask+r.id
			}
			if strings.EqualFold(r.Name, name) && slices.Contains([]string{"A", "AAAA", "CNAME", "TXT"}, r.Type) {
				r.Value = namecomPlain(r)
				out = append(out, r)
			}
		}
		page = namecomNext(page, a.NextPage)
	}
	return out, nil
}

// namecomFull is not full: a host there is always inside the domain, also one that ends like the domain itself.
func namecomFull(zone, host string) string {
	if host = strings.ToLower(host); host == "" || host == "@" {
		return zone
	}
	return host + "." + zone
}

// namecomPlain writes a value the way it is compared.
func namecomPlain(r record) string {
	switch r.Type {
	case "TXT":
		return unquoted(r.Value)
	case "CNAME":
		return strings.TrimSuffix(r.Value, ".")
	}
	if ip, err := netip.ParseAddr(r.Value); err == nil {
		return ip.String()
	}
	return r.Value
}

// add looks first: when the answer to an earlier try got lost, the record is there already. Name.com would refuse a
// second one, or one of the two would stay for ever.
func (b namecomBook) add(ctx context.Context, zone string, r record) error {
	r.Value = namecomPlain(r)
	all, err := b.records(ctx, zone, r.Name)
	if err != nil || slices.ContainsFunc(all, r.same) {
		return err
	}
	in := struct {
		Host   string `json:"host"`
		Type   string `json:"type"`
		Answer string `json:"answer"`
		TTL    int    `json:"ttl"`
	}{under(zone, r.Name, "@"), r.Type, r.Value, max(r.TTL, namecomLeastTTL)}
	if r.Type == "CNAME" && (in.Host == "@" || strings.HasPrefix(r.id, namecomMask)) {
		in.Type = "ANAME" // a CNAME may not stand at the domain itself
	}
	return b.do(ctx, http.MethodPost, namecomPath(zone), nil, in, nil)
}

// drop reads first, also when it knows the id: a line keeps it when somebody gives it another value.
func (b namecomBook) drop(ctx context.Context, zone string, r record) error {
	all, err := b.records(ctx, zone, r.Name)
	if err != nil {
		return err
	}
	r.Value = namecomPlain(r)
	all = slices.DeleteFunc(all, func(l record) bool { return !l.same(r) })
	if len(all) == 0 {
		return nil
	}
	line := all[max(0, slices.IndexFunc(all, func(l record) bool { return l.id == r.id }))]
	err = b.do(ctx, http.MethodDelete, namecomPath(zone)+"/"+strings.TrimPrefix(line.id, namecomMask), nil, nil, nil)
	if refused(err).Status == http.StatusNotFound { // somebody was faster
		return nil
	}
	return err
}
