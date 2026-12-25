package rent

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

const (
	bunnyPage     = 1000 // the most in one answer
	bunnyLeastTTL = 60   // bunny.net names no least; this is the shortest its documentation shows
	bunnyTries    = 4    // for a change while somebody else changes the same domain
)

var bunnyKind = &kind{
	ID: "bunny", Name: "bunny.net", Base: "https://api.bunny.net", Make: "https://dash.bunny.net/account/scoped-api-keys",
	Fields: []Field{{ID: "key", Label: core.T("API key", "API anahtarı"), Help: core.T("It begins with bnyscpd_.", "bnyscpd_ ile başlar."), Secret: true}},
	Steps: []core.Text{
		core.T("Sign in at bunny.net, open “Account” and then “Scoped API keys”, and click “Create API Key”.", "bunny.net'te oturum açın, önce “Account”, sonra “Scoped API keys” sayfasını açın ve “Create API Key” düğmesine tıklayın."),
		core.T("Type a name, such as Gocker. Under “Expires” choose how long the key works. After that day Gocker can no longer change names there until you give it a new one. Leave “Allowed IPs” empty, unless the address of this machine never changes.", "Gocker gibi bir ad yazın. “Expires” altında anahtarın ne kadar süre çalışacağını seçin. O günden sonra siz yeni bir anahtar verene kadar Gocker orada adları değiştiremez. Bu makinenin adresi değişebiliyorsa “Allowed IPs” alanını boş bırakın."),
		core.T("Under “Permissions” add only DNS, choose “All” and select only the permission to update. It includes reading. With it Gocker can change records, but not delete a domain.", "“Permissions” altında yalnızca DNS ürününü ekleyin, “All” seçeneğini seçin ve yalnızca güncelleme (Update) iznini verin. Okuma da buna dahildir. Bu izinle Gocker kayıtları değiştirebilir ama bir alan adını silemez."),
		core.T("Click “Create API Key” and copy the key. bunny.net shows it only once.", "“Create API Key” düğmesine tıklayın ve anahtarı kopyalayın. bunny.net onu yalnızca bir kez gösterir."),
	},
	Note: core.T(
		"The key has to reach all domains in the account: bunny.net does not list the domains for a key that is limited to some of them. Names only work for domains that use the name servers of bunny.net.",
		"Anahtar hesaptaki tüm alan adlarına erişebilmelidir: bunny.net, bazı alan adlarıyla sınırlı bir anahtara alan adlarını listelemez. Adlar yalnızca bunny.net'in ad sunucularını kullanan alan adlarında çalışır."),
	names: bunnyNames,
}

var (
	bunnyTypes = map[string]int{"A": 0, "AAAA": 1, "CNAME": 2, "TXT": 3}
	// These exist only at bunny.net. They lead a whole name somewhere, and the API does not tell enough about them to
	// make them again.
	bunnyOwn = map[int]string{5: "Redirect", 6: "Flatten", 7: "Pull Zone", 11: "Script"}
)

type bunnyBook struct{ wire }

func bunnyNames(k key, base string, c *http.Client) (book, error) {
	secret := strings.TrimSpace(k["key"])
	return &bunnyBook{wire{name: "bunny.net", base: base, http: c,
		sign: func(r *http.Request, _ []byte) error { r.Header.Set("AccessKey", secret); return nil },
		words: func(_ int, body []byte) (code, said string) {
			var a struct{ ErrorKey, Message string }
			_ = json.Unmarshal(body, &a)
			return a.ErrorKey, a.Message
		},
		means: func(status int, _, _ string) *core.Error {
			switch status {
			case http.StatusForbidden:
				return core.Conflict("key_rights", core.T(
					"bunny.net does not let this key do that. It needs the permission to update DNS for all domains. If you filled in “Allowed IPs”, the address of this machine must be among them. A key cannot be changed there, so make a new one.",
					"bunny.net bu anahtara izin vermiyor. Anahtarın tüm alan adları için DNS güncelleme iznine ihtiyacı var. “Allowed IPs” alanını doldurduysanız bu makinenin adresi de orada olmalıdır. Orada bir anahtar sonradan değiştirilemez, bu yüzden yeni bir tane oluşturun."))
			case http.StatusNotFound:
				return core.Conflict("zone_gone", core.T(
					"bunny.net does not know this domain in your account. Look there under DNS whether it still exists.",
					"bunny.net hesabınızda bu alan adını bulamıyor. Orada DNS altında hâlâ durup durmadığına bakın."))
			case http.StatusConflict:
				return core.Conflict("zone_busy", core.T(
					"Somebody else is changing this domain at bunny.net right now. Please try again in a moment.",
					"Şu anda bunny.net'te bu alan adını başka biri değiştiriyor. Lütfen birazdan yeniden deneyin."))
			}
			return nil
		}}}, nil
}

// bunnyLine is a record as it stands there. The settings we never make are kept, so that a line we took away comes back
// as it was.
type bunnyLine struct {
	ID       int64 `json:"Id,omitempty"`
	Type     int
	Name     string // inside the domain, "" for the domain itself
	Value    string
	TTL      int  `json:"Ttl,omitempty"`
	Disabled bool `json:",omitempty"`

	Accelerated bool `json:",omitempty"` // visitors go through the CDN of bunny.net

	Weight, MonitorType, SmartRoutingType, GeolocationLatitude, GeolocationLongitude, LatencyZone, AutoSslIssuance, Comment any `json:",omitempty"`
}

// bunnyPages reads a list to its end.
func bunnyPages[T any](ctx context.Context, b *bunnyBook, path string, q url.Values) (all []T, err error) {
	q.Set("perPage", strconv.Itoa(bunnyPage))
	for n := 1; ; n++ {
		q.Set("page", strconv.Itoa(n))
		var p struct {
			Items        []T
			HasMoreItems bool
		}
		if err := b.do(ctx, "GET", path, q, nil, &p); err != nil {
			return nil, err
		}
		all = append(all, p.Items...)
		if !p.HasMoreItems || len(p.Items) == 0 {
			return all, nil
		}
	}
}

// try reads the domains, then asks to delete a record that cannot exist in a domain that cannot exist. A key that may
// change records hears that there is none, any other that it may not ask.
func (b *bunnyBook) try(ctx context.Context) error {
	if err := b.do(ctx, "GET", "/dnszone", url.Values{"perPage": {"5"}, "view": {"1"}}, nil, nil); err != nil {
		return err
	}
	err := b.do(ctx, "DELETE", "/dnszone/0/records/0", nil, nil, nil)
	if s := refused(err).Status; s == http.StatusNotFound || s == http.StatusBadRequest {
		return nil
	}
	return err
}

func (b *bunnyBook) zones(ctx context.Context) (out []string, err error) {
	all, err := bunnyPages[struct{ Domain string }](ctx, b, "/dnszone", url.Values{"view": {"1"}}) // 1 = the short form
	for _, z := range all {
		out = append(out, strings.ToLower(strings.TrimSuffix(z.Domain, ".")))
	}
	return out, err
}

// lines returns everything that stands in a domain, and the path to it. bunny.net finds exactly this domain, never the
// one above it.
func (b *bunnyBook) lines(ctx context.Context, zone string) (path string, all []bunnyLine, err error) {
	var z struct{ ID int64 }
	if err := b.do(ctx, "GET", "/dnszone/resolve", url.Values{"domain": {zone}}, nil, &z); err != nil {
		return "", nil, err
	}
	path = "/dnszone/" + strconv.FormatInt(z.ID, 10) + "/records"
	all, err = bunnyPages[bunnyLine](ctx, b, path, url.Values{})
	return path, all, err
}

func (b *bunnyBook) records(ctx context.Context, zone, name string) ([]record, error) {
	_, all, err := b.lines(ctx, zone)
	if err != nil {
		return nil, err
	}
	return bunnyRecords(all, zone, name)
}

// bunnyRecords leaves out lines that are switched off: nobody gets them as an answer. It shows the kinds that only
// bunny.net has as a CNAME, because they lead the name somewhere just the same.
func bunnyRecords(all []bunnyLine, zone, name string) (out []record, err error) {
	for _, l := range all {
		if l.Disabled || !strings.EqualFold(full(zone, l.Name), name) {
			continue
		}
		r := record{Name: strings.ToLower(name), Value: l.Value, TTL: l.TTL}
		switch own := bunnyOwn[l.Type]; {
		case own != "":
			r.Type, r.Value = "CNAME", strings.TrimSpace(own+" "+l.Value)
		case l.Type == bunnyTypes["TXT"]:
			r.Type, r.Value = "TXT", unquoted(l.Value)
		case l.Type == bunnyTypes["CNAME"]:
			r.Type, r.Value = "CNAME", strings.TrimSuffix(l.Value, ".")
		case l.Type == bunnyTypes["AAAA"]:
			r.Type = "AAAA"
		case l.Type == bunnyTypes["A"]:
			r.Type = "A"
		default:
			continue
		}
		raw, err := json.Marshal(l)
		if err != nil {
			return nil, err
		}
		r.id = string(raw)
		out = append(out, r)
	}
	return out, nil
}

func bunnyRead(id string) (l bunnyLine) {
	_ = json.Unmarshal([]byte(id), &l)
	return l
}

// add writes a line. One that was read before comes back with all its settings, unless it never went away: whoever
// could not finish puts everything back, also what bunny.net refused to delete.
func (b *bunnyBook) add(ctx context.Context, zone string, r record) error {
	path, all, err := b.lines(ctx, zone)
	if err != nil {
		return err
	}
	l := bunnyLine{Type: bunnyTypes[r.Type], Name: under(zone, r.Name, ""), Value: r.Value, TTL: max(r.TTL, bunnyLeastTTL)}
	if r.id != "" {
		l = bunnyRead(r.id)
		if bunnyOwn[l.Type] != "" || slices.ContainsFunc(all, func(x bunnyLine) bool { return x.ID == l.ID }) {
			return nil
		}
		l.ID = 0
	}
	return b.change(ctx, "PUT", path, l)
}

// drop reads first even when it knows the ID: somebody may have given that line another value since.
func (b *bunnyBook) drop(ctx context.Context, zone string, r record) error {
	path, all, err := b.lines(ctx, zone)
	var there []record
	if err == nil {
		there, err = bunnyRecords(all, zone, r.Name)
	}
	if err == nil {
		i := slices.IndexFunc(there, func(x record) bool {
			return x.same(r) && (r.id == "" || bunnyRead(r.id).ID == bunnyRead(x.id).ID)
		})
		if i < 0 {
			return nil
		}
		l := bunnyRead(there[i].id)
		if own := bunnyOwn[l.Type]; own != "" {
			return core.Conflict("record_stays", core.Tf(
				"At bunny.net a record of the kind %s stands under %s. Gocker could not make it again, so it does not delete it. Delete it there under DNS if you no longer need it, then try again.",
				"bunny.net'te %s türünde bir kayıt %s altında duruyor. Gocker onu yeniden oluşturamayacağı için silmez. Artık gerekmiyorsa orada DNS altında silin ve yeniden deneyin.", own, r.Name))
		}
		if l.Accelerated && r.id != "" { // without an ID it is a line of ours, which nobody has to put back
			return core.Conflict("record_stays", core.Tf(
				"At bunny.net CDN Acceleration is on for %s. Gocker may not be able to turn it on again, so it does not delete this record. Turn it off there under DNS, then try again.",
				"bunny.net'te %s için CDN Acceleration açık. Gocker onu yeniden açamayabileceği için bu kaydı silmez. Orada DNS altında kapatın ve yeniden deneyin.", r.Name))
		}
		err = b.change(ctx, "DELETE", path+"/"+strconv.FormatInt(l.ID, 10), nil)
	}
	if refused(err).Status == http.StatusNotFound {
		return nil
	}
	return err
}

// change asks again when somebody else is changing the same domain, as bunny.net wants it.
func (b *bunnyBook) change(ctx context.Context, method, path string, in any) error {
	for n := 1; ; n++ {
		err := b.do(ctx, method, path, nil, in, nil)
		if refused(err).Status != http.StatusConflict || n == bunnyTries {
			return err
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(pause):
		}
	}
}
