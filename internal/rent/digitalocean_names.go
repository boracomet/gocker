package rent

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/boracomet/gocker/internal/core"
)

// The right "update" lets a key write and delete records, but not add or delete a whole domain. That takes "create" and
// "delete", which is why nobody is asked for them.
var digitaloceanNamesSteps = []core.Text{
	core.T("Sign in at DigitalOcean, open Account and then API in the menu, and press Generate New Token.", "DigitalOcean'da oturum açın, menüden önce Account, sonra API sayfasını açın ve Generate New Token düğmesine basın."),
	core.T("Type a name, such as Gocker. Under Expiration choose how long the token works. After that day Gocker can no longer change names there until you give it a new one.", "Gocker gibi bir ad yazın. Expiration altında anahtarın ne kadar süre çalışacağını seçin. O günden sonra siz yeni bir anahtar verene kadar Gocker orada adları değiştiremez."),
	digitaloceanNamesScope,
	core.T("Press Generate Token and copy the token. DigitalOcean shows it only once.", "Generate Token düğmesine basın ve anahtarı kopyalayın. DigitalOcean onu yalnızca bir kez gösterir."),
}

var digitaloceanNamesScope = core.T("Under Scopes choose Custom Scopes and tick read and update for domain. With these two Gocker can change the records of your domains, but not delete a domain.", "Scopes altında Custom Scopes seçeneğini seçin ve domain için read ve update kutularını işaretleyin. Bu ikisiyle Gocker alan adlarınızın kayıtlarını değiştirebilir ama bir alan adını silemez.")

var digitaloceanNamesNote = core.T("The token works for all domains in the account. DigitalOcean cannot limit it to one of them.", "Anahtar hesaptaki tüm alan adları için geçerlidir. DigitalOcean onu tek bir alan adıyla sınırlayamaz.")

const digitaloceanNamesLeastTTL = 30

type digitaloceanBook struct{ wire }

func digitaloceanNames(k key, base string, c *http.Client) (book, error) {
	return &digitaloceanBook{wire{name: "DigitalOcean", base: base, http: c, sign: bearer(strings.TrimSpace(k["token"])),
		words: func(_ int, body []byte) (code, said string) {
			var a struct{ ID, Message string }
			_ = json.Unmarshal(body, &a)
			return a.ID, a.Message
		},
		means: func(status int, _, _ string) *core.Error {
			if status != http.StatusNotFound {
				return nil
			}
			return core.Conflict("zone_gone", core.T("DigitalOcean does not know this domain in your account. Look there under Networking, Domains whether it still exists.", "DigitalOcean hesabınızda bu alan adını bulamıyor. Orada Networking, Domains altında hâlâ durup durmadığına bakın."))
		}}}, nil
}

func digitaloceanNamesPath(zone string) string {
	return "/domains/" + url.PathEscape(zone) + "/records"
}

// try reads a domain, then asks for a record without a type, which DigitalOcean cannot make, and for the deletion of
// record 0, which does not exist. It says no to both, but another no when the key may not even ask.
func (b *digitaloceanBook) try(ctx context.Context) error {
	var a digitaloceanBookPage
	if err := b.do(ctx, "GET", "/domains", url.Values{"per_page": {"1"}}, nil, &a); err != nil {
		return err
	}
	zone := "example.invalid"
	if len(a.Domains) > 0 {
		zone = a.Domains[0].Name
	}
	path := digitaloceanNamesPath(zone)
	for _, err := range []error{b.do(ctx, "POST", path, nil, struct{}{}, nil), b.do(ctx, "DELETE", path+"/0", nil, nil, nil)} {
		var told *core.Error
		if errors.As(err, &told) && (told.Code == "bad_key" || told.Code == "key_rights" || told.Code == "company_away") {
			return err
		}
	}
	return nil
}

type digitaloceanBookPage struct {
	Domains []struct{ Name string }
	Records []struct {
		ID               int64
		Type, Name, Data string
		TTL              int
	} `json:"domain_records"`
	Links struct{ Pages struct{ Next string } }
}

func (b *digitaloceanBook) pages(ctx context.Context, path string, q url.Values, each func(digitaloceanBookPage)) error {
	q.Set("per_page", "200")
	for n := 1; ; n++ {
		q.Set("page", strconv.Itoa(n))
		var p digitaloceanBookPage
		if err := b.do(ctx, "GET", path, q, nil, &p); err != nil {
			return err
		}
		each(p)
		if p.Links.Pages.Next == "" || len(p.Domains)+len(p.Records) == 0 {
			return nil
		}
	}
}

func (b *digitaloceanBook) zones(ctx context.Context) (all []string, err error) {
	err = b.pages(ctx, "/domains", url.Values{}, func(p digitaloceanBookPage) {
		for _, d := range p.Domains {
			all = append(all, strings.ToLower(strings.TrimSuffix(d.Name, ".")))
		}
	})
	return all, err
}

func (b *digitaloceanBook) records(ctx context.Context, zone, name string) (all []record, err error) {
	q := url.Values{}
	// The documentation does not say what a star means to the filter, so for such a name everything is read.
	if !strings.HasPrefix(name, "*") {
		q.Set("name", strings.ToLower(name))
	}
	err = b.pages(ctx, digitaloceanNamesPath(zone), q, func(p digitaloceanBookPage) {
		for _, x := range p.Records {
			// Not full(): names never come with the domain here, and somebody's "www.example.com" inside example.com
			// is www.example.com.example.com.
			r := record{Type: x.Type, Name: zone, Value: x.Data, TTL: x.TTL, id: strconv.FormatInt(x.ID, 10)}
			if x.Name != "@" {
				r.Name = strings.ToLower(x.Name) + "." + zone
			}
			switch x.Type {
			case "A", "AAAA":
			case "TXT":
				r.Value = unquoted(x.Data)
			case "CNAME":
				if r.Value = strings.TrimSuffix(x.Data, "."); r.Value == "@" {
					r.Value = zone
				}
			default:
				continue
			}
			if strings.EqualFold(r.Name, name) {
				all = append(all, r)
			}
		}
	})
	return all, err
}

func (b *digitaloceanBook) add(ctx context.Context, zone string, r record) error {
	data := r.Value
	if r.Type == "CNAME" {
		data = strings.TrimSuffix(data, ".") + "." // without the point DigitalOcean refuses it
	}
	return b.do(ctx, "POST", digitaloceanNamesPath(zone), nil, map[string]any{
		"type": r.Type, "name": under(zone, strings.ToLower(r.Name), "@"), "data": data, "ttl": max(r.TTL, digitaloceanNamesLeastTTL),
	}, nil)
}

// drop reads first even when it knows the ID: somebody may have given that record another value since. The API has been
// seen to list the text of a certificate in small letters while the name servers had it right, so it is also looked for
// that way. Otherwise it would stay for ever.
func (b *digitaloceanBook) drop(ctx context.Context, zone string, r record) error {
	there, err := b.records(ctx, zone, r.Name)
	if err == nil {
		find := func(r record) int {
			return slices.IndexFunc(there, func(x record) bool { return x.same(r) && (r.id == "" || r.id == x.id) })
		}
		i := find(r)
		if i < 0 && r.Type == "TXT" && strings.HasPrefix(r.Name, "_acme-challenge.") {
			r.Value = strings.ToLower(r.Value)
			i = find(r)
		}
		if i < 0 {
			return nil
		}
		err = b.do(ctx, "DELETE", digitaloceanNamesPath(zone)+"/"+there[i].id, nil, nil, nil)
	}
	if refused(err).Status == http.StatusNotFound {
		return nil
	}
	return err
}
