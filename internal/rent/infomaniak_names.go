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
	infomaniakName   = "Infomaniak"
	infomaniakNoZone = "zone_does_not_exists" // object_not_found is what they say when we may not see something
)

var infomaniakKind = &kind{
	ID:   "infomaniak",
	Name: infomaniakName,
	Fields: []Field{{
		ID: "token", Secret: true,
		Label: core.T("API token", "API token'ı"),
		Help:  core.T("Infomaniak shows it only once, right after you make it.", "Infomaniak onu yalnızca bir kez, oluşturduğunuz anda gösterir."),
	}},
	Make: "https://manager.infomaniak.com/v3/ng/profile/user/token/list",
	Steps: []core.Text{
		core.T("Open the API tokens in the Infomaniak Manager and press \"Create a token\".", "Infomaniak Manager'da API token'larını açın ve \"Create a token\" düğmesine basın."),
		core.T("Choose only these rights: domain:read, dns:read and dns:write. Leave the validity at unlimited, or make a new token before it ends.", "Yalnızca şu izinleri seçin: domain:read, dns:read ve dns:write. Geçerlilik süresini sınırsız bırakın ya da süre dolmadan yeni bir token oluşturun."),
		core.T("Confirm with the password of your account, copy the token and paste it here.", "Hesabınızın parolasıyla onaylayın, token'ı kopyalayıp buraya yapıştırın."),
		core.T("A token reaches every domain its user may manage. To limit it to one domain, let a user of your organization make it who has access to this domain only.", "Bir token, kullanıcısının yönetebildiği tüm alan adlarına erişir. Tek bir alan adıyla sınırlamak için onu, kuruluşunuzda yalnızca bu alan adına erişimi olan bir kullanıcı oluştursun."),
	},
	Note:  core.T("Infomaniak allows 60 requests per minute, and switches a token off when nobody uses it for a year. A domain you bought elsewhere needs a DNS zone at Infomaniak first.", "Infomaniak dakikada 60 isteğe izin verir ve bir yıl kullanılmayan token'ı kapatır. Başka yerden aldığınız bir alan adı için önce Infomaniak'ta bir DNS bölgesi gerekir."),
	Base:  "https://api.infomaniak.com",
	names: infomaniakNames,
}

type infomaniakBook struct{ wire wire }

// infomaniakLine is one record. Every record there has a number of its own, so nothing else is touched by a change.
type infomaniakLine struct {
	ID     int64  `json:"id"`
	Source string `json:"source"`
	Type   string `json:"type"`
	TTL    int    `json:"ttl"`
	Target string `json:"target"`
	zone   string
}

func infomaniakNames(k key, base string, c *http.Client) (book, error) {
	token := strings.TrimSpace(k["token"])
	if token == "" || strings.ContainsFunc(token, func(r rune) bool { return r <= ' ' || r > '~' }) {
		return nil, errKey(infomaniakName)
	}
	return &infomaniakBook{wire{name: infomaniakName, base: base, http: c, sign: bearer(token), words: infomaniakWords, means: infomaniakMeans}}, nil
}

func infomaniakWords(_ int, body []byte) (string, string) {
	var no struct {
		Error struct {
			Code        string `json:"code"`
			Description string `json:"description"`
			Errors      []struct {
				Description string `json:"description"`
			} `json:"errors"`
		} `json:"error"`
	}
	json.Unmarshal(body, &no)
	said := []string{no.Error.Description}
	for _, e := range no.Error.Errors {
		said = append(said, e.Description)
	}
	return no.Error.Code, strings.Join(said, " ")
}

func infomaniakMeans(status int, code, said string) *core.Error {
	switch {
	case status == http.StatusTooManyRequests:
		return core.Unavailable("company_away", core.T("Infomaniak allows only 60 requests per minute. Please wait a minute and try again.", "Infomaniak dakikada yalnızca 60 isteğe izin veriyor. Lütfen bir dakika bekleyip yeniden deneyin."))
	case strings.HasPrefix(code, "cannot_"): // comes with 500, but the company is not away
		return errRefused(infomaniakName, said)
	case code == infomaniakNoZone:
		return core.Conflict("company_refused", core.T("Infomaniak does not keep the DNS of this domain. Add a DNS zone for it there first.", "Bu alan adının DNS'i Infomaniak'ta tutulmuyor. Önce orada onun için bir DNS bölgesi ekleyin."))
	case code == "dns_record_mutual_exclusion":
		return core.Conflict("company_refused", core.T("Another record under this name stands in the way. Delete it at Infomaniak and try again.", "Bu ad altındaki başka bir kayıt buna engel oluyor. Onu Infomaniak'ta silip yeniden deneyin."))
	}
	return nil
}

func infomaniakZone(zone string) string { return "/2/zones/" + url.PathEscape(zone) }

// ask sends a request about one domain. Infomaniak also answers 401 when the key is right but lacks a right.
func (b *infomaniakBook) ask(ctx context.Context, method, path string, q url.Values, in, out any) error {
	err := b.wire.do(ctx, method, path, q, in, out)
	if no := refused(err); no.Status == http.StatusUnauthorized {
		return errRights(infomaniakName).With(&no)
	}
	return err
}

func (b *infomaniakBook) try(ctx context.Context) error {
	var some struct {
		Data []struct {
			Name string `json:"name"`
		} `json:"data"`
	}
	err := b.wire.do(ctx, http.MethodGet, "/2/domains/domains", url.Values{"page": {"1"}, "per_page": {"5"}}, nil, &some)
	for _, d := range some.Data { // the first ones may belong to a colleague
		err = b.may(ctx, d.Name)
		if no := refused(err).Status; no != http.StatusUnauthorized && no != http.StatusForbidden {
			return err
		}
	}
	return err
}

// may tells whether the key may change the DNS of a domain. No answer of the company says that. So we ask for a change
// that cannot happen, of a record that does not exist to a TTL that is not allowed, and only look whether the key is
// what they mind.
func (b *infomaniakBook) may(ctx context.Context, zone string) error {
	path := infomaniakZone(zone)
	if err := b.ask(ctx, http.MethodGet, path, nil, nil, nil); err != nil && refused(err).Status != http.StatusNotFound {
		return err
	}
	err := b.ask(ctx, http.MethodPut, path+"/records/0", nil, map[string]int{"ttl": 1}, nil)
	no := refused(err)
	if slices.Contains([]int{http.StatusBadRequest, http.StatusNotFound, http.StatusUnprocessableEntity}, no.Status) || no.Code == "cannot_update_object" {
		return nil
	}
	return err
}

func (b *infomaniakBook) zones(ctx context.Context) ([]string, error) {
	var all []string
	for page := 1; ; page++ {
		var some struct {
			Pages int `json:"pages"`
			Data  []struct {
				Name string `json:"name"`
			} `json:"data"`
		}
		q := url.Values{"page": {strconv.Itoa(page)}, "per_page": {"100"}, "order_by": {"name"}}
		if err := b.wire.do(ctx, http.MethodGet, "/2/domains/domains", q, nil, &some); err != nil {
			return nil, err
		}
		for _, d := range some.Data {
			all = append(all, strings.ToLower(strings.TrimSuffix(d.Name, ".")))
		}
		if page >= some.Pages || len(some.Data) == 0 {
			return all, nil
		}
	}
}

// lines reads a domain in one piece. In pages, a record would slip through when somebody deletes one before it.
func (b *infomaniakBook) lines(ctx context.Context, zone string) ([]infomaniakLine, error) {
	var z struct {
		Data struct {
			Records []infomaniakLine `json:"records"`
		} `json:"data"`
	}
	if err := b.ask(ctx, http.MethodGet, infomaniakZone(zone), url.Values{"with": {"records"}}, nil, &z); err != nil {
		return nil, err
	}
	all := z.Data.Records
	if all == nil { // they did not send what we asked for, which is not the same as none
		return nil, errAway(infomaniakName)
	}
	for i := range all {
		all[i].zone = zone
	}
	return all, nil
}

// look reads a domain and, where it hands the name over to a domain inside of it, that one too. home is the domain in
// which a record for the name counts. When that is not at Infomaniak, it returns what it read and an error with
// infomaniakNoZone.
func (b *infomaniakBook) look(ctx context.Context, zone, name string) (home string, all []infomaniakLine, err error) {
	name = strings.ToLower(name)
	for home != zone {
		some, err := b.lines(ctx, zone)
		if no := refused(err); no.Code == infomaniakNoZone && home != "" {
			err = errInfomaniakElsewhere(name).With(&no)
		}
		if err != nil {
			return "", all, err
		}
		all, home = append(all, some...), zone
		for _, l := range some {
			at := full(home, l.Source)
			if l.Type == "NS" && at != home && (name == at || strings.HasSuffix(name, "."+at)) && (zone == home || len(at) < len(zone)) {
				zone = at
			}
		}
	}
	return home, all, nil
}

func (l infomaniakLine) record() record {
	r := record{Type: l.Type, Name: full(l.zone, l.Source), Value: l.Target, TTL: l.TTL}
	switch l.Type {
	case "TXT":
		r.Value = unquoted(l.Target)
	case "CNAME":
		r.Value = strings.TrimSuffix(l.Target, ".")
	case "A", "AAAA":
		if ip, err := netip.ParseAddr(l.Target); err == nil {
			r.Value = ip.String()
		}
	}
	return r
}

func (b *infomaniakBook) records(ctx context.Context, zone, name string) ([]record, error) {
	home, all, err := b.look(ctx, zone, name)
	if err != nil {
		return nil, err
	}
	var out []record
	for _, l := range all {
		r := l.record()
		if l.zone == home && strings.EqualFold(r.Name, name) && slices.Contains([]string{"A", "AAAA", "CNAME", "TXT"}, r.Type) {
			out = append(out, r)
		}
	}
	return out, nil
}

func (b *infomaniakBook) add(ctx context.Context, zone string, r record) error {
	home, all, err := b.look(ctx, zone, r.Name)
	if err != nil {
		return err
	}
	there := func(l infomaniakLine) bool { return l.zone == home && l.record().same(r) }
	if slices.ContainsFunc(all, there) {
		return nil
	}
	in := struct {
		Source string `json:"source,omitempty"` // none = the domain itself
		Type   string `json:"type"`
		TTL    int    `json:"ttl"`
		Target string `json:"target"`
	}{under(home, strings.ToLower(r.Name), ""), r.Type, min(max(r.TTL, 60), 86400), r.Value}
	err = b.ask(ctx, http.MethodPost, infomaniakZone(home)+"/records", nil, in, nil)
	if refused(err).Code == "dns_record_already_exists" { // somebody was faster; it is only right when it is this one
		if all, e := b.lines(ctx, home); e == nil && slices.ContainsFunc(all, there) {
			return nil
		}
	}
	return err
}

// drop looks for the record anew each time: a number may stand for something else by now, when somebody changed it.
func (b *infomaniakBook) drop(ctx context.Context, zone string, r record) error {
	_, all, err := b.look(ctx, zone, r.Name)
	if err != nil && refused(err).Code != infomaniakNoZone {
		return err
	}
	for _, l := range slices.Backward(all) { // the domain that counts comes last
		if !l.record().same(r) {
			continue
		}
		var done struct {
			Data any `json:"data"`
		}
		err := b.ask(ctx, http.MethodDelete, infomaniakZone(l.zone)+"/records/"+strconv.FormatInt(l.ID, 10), nil, struct{}{}, &done)
		if refused(err).Status == http.StatusNotFound {
			return nil
		}
		if err == nil && done.Data == false {
			return errRefused(infomaniakName, "")
		}
		return err
	}
	return nil
}

func errInfomaniakElsewhere(name string) *core.Error {
	return core.Conflict("company_refused", core.Tf("The domain at Infomaniak hands %s over to other name servers. Make the record there.", "Infomaniak'taki alan adı %s adını başka ad sunucularına devrediyor. Kaydı orada oluşturun.", name))
}
