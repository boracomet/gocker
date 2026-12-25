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

// The names at Akamai are built from https://techdocs.akamai.com/linode-api/reference/get-domains and the pages beside
// it. Every record there is a line of its own with its own number, so nothing else is touched when one comes or goes.

var linodeNamesSteps = []core.Text{
	core.T("Sign in to Cloud Manager, click your name at the top right and choose “API Tokens”.",
		"Cloud Manager'da oturum açın, sağ üstte adınıza tıklayın ve “API Tokens” seçin."),
	core.T("Click “Create a Personal Access Token” and type a label, such as Gocker. Under “Expiry” choose the longest time: when the token has expired, names can no longer be changed from here.",
		"“Create a Personal Access Token” düğmesine tıklayın ve Gocker gibi bir ad yazın. “Expiry” altında en uzun süreyi seçin: token'ın süresi dolunca adlar artık buradan değiştirilemez."),
	linodeNamesScope,
	core.T("Click “Create Token”, copy the token right away and paste it here.", "“Create Token” düğmesine tıklayın, token'ı hemen kopyalayıp buraya yapıştırın."),
}

// linodeNamesScope is the step that is different when the same token also opens servers.
var linodeNamesScope = core.T("Choose “Read/Write” for Domains. Everything else can stay at “No Access” when the token is only for names.",
	"Domains için “Read/Write” seçin. Token yalnızca adlar içinse geri kalan her şey “No Access” olarak kalabilir.")

var linodeNamesNote = core.T("Akamai answers for your domains only while at least one Linode server exists in your account. The token works for all domains its user may change. If it should reach only one of them, make it as a user of your account who may change only that domain.",
	"Akamai, alan adlarınızı yalnızca hesabınızda en az bir Linode sunucusu varken yanıtlar. Token, kullanıcısının değiştirebildiği tüm alan adları için geçerlidir. Yalnızca birine ulaşsın istiyorsanız token'ı, hesabınızda sadece o alan adını değiştirebilen bir kullanıcıyla oluşturun.")

func linodeNames(k key, base string, c *http.Client) (book, error) {
	return linodeBook{&wire{name: "Akamai", base: base, http: c, sign: bearer(strings.TrimSpace(k["token"])), words: linodeBookWords, means: linodeBookMeans}}, nil
}

type linodeBook struct{ *wire }

func linodeBookWords(_ int, body []byte) (code, said string) {
	var a struct {
		Errors []struct{ Field, Reason string }
	}
	_ = json.Unmarshal(body, &a) // what is no JSON has no words
	var all []string
	for _, e := range a.Errors {
		if code == "" {
			code = e.Field
		}
		all = append(all, e.Reason)
	}
	return code, strings.Join(all, " ")
}

func linodeBookMeans(status int, _, said string) *core.Error {
	switch {
	case status == http.StatusUnauthorized && strings.Contains(strings.ToLower(said), "not authorized"): // the token is right, but has no rights here
		return errRights("Akamai")
	case status == http.StatusNotFound:
		return linodeBookGone()
	}
	return nil
}

func linodeBookGone() *core.Error {
	return core.Conflict("zone_gone", core.T("Akamai has no such domain in your account that can be changed there. Look under “Domains” in Cloud Manager whether it is still there and active.",
		"Akamai hesabınızda değiştirilebilen böyle bir alan adı yok. Cloud Manager'da “Domains” altında hâlâ durup durmadığına ve etkin olup olmadığına bakın."))
}

// linodeBookList reads all pages of a list. When its length changes on the way, an entry may have slipped to a page
// that was read already, so it begins again.
func linodeBookList[T any](ctx context.Context, l linodeBook, path string) (all []T, err error) {
	for page, length, again := 1, 0, 0; ; page++ {
		var a struct {
			Data           []T
			Pages, Results int
		}
		if err := l.do(ctx, "GET", path, url.Values{"page": {strconv.Itoa(page)}, "page_size": {"500"}}, nil, &a); err != nil {
			return nil, err
		}
		if page > 1 && a.Results != length {
			if again++; again > 5 {
				return nil, errAway(l.name)
			}
			all, page = nil, 0
			continue
		}
		length = a.Results
		if all = append(all, a.Data...); page >= a.Pages {
			return all, nil
		}
	}
}

// linodeBookScopes notes what the token may do. The company says it in a header of every answer.
type linodeBookScopes struct {
	next http.RoundTripper
	got  string
}

func (s *linodeBookScopes) RoundTrip(r *http.Request) (*http.Response, error) {
	res, err := s.next.RoundTrip(r)
	if err == nil {
		s.got = res.Header.Get("X-OAuth-Scopes")
	}
	return res, err
}

func (l linodeBook) try(ctx context.Context) error {
	c, w := *l.http, *l.wire
	may := &linodeBookScopes{next: c.Transport}
	if may.next == nil {
		may.next = http.DefaultTransport
	}
	c.Transport, w.http = may, &c
	if err := w.do(ctx, "GET", "/domains", url.Values{"page_size": {"25"}}, nil, nil); err != nil {
		return err
	}
	// "*" stands for everything, and without a list we do not know.
	if strings.Contains(may.got, ":") && !strings.Contains(may.got, "domains:read_write") {
		return errRights(l.name)
	}
	return nil
}

type linodeBookZone struct {
	ID                   int64
	Domain, Type, Status string
}

// all leaves out copies of domains that are kept elsewhere.
func (l linodeBook) all(ctx context.Context) ([]linodeBookZone, error) {
	z, err := linodeBookList[linodeBookZone](ctx, l, "/domains")
	return slices.DeleteFunc(z, func(z linodeBookZone) bool { return z.Type == "slave" }), err
}

func (l linodeBook) zones(ctx context.Context) ([]string, error) {
	all, err := l.all(ctx)
	if err != nil {
		return nil, err
	}
	var user struct { // stays empty for a user who may do everything
		Domain []struct {
			ID          int64
			Permissions string
		}
	}
	// Where the user may not even ask this, every domain is offered, and a refusal tells people later. The key itself is
	// right, or there would be no list.
	if err := l.do(ctx, "GET", "/profile/grants", nil, nil, &user); err != nil {
		if s := refused(err).Status; s != http.StatusUnauthorized && s != http.StatusForbidden {
			return nil, err
		}
	}
	var out []string
	for _, z := range all {
		fixed := z.Status == "disabled"
		for _, g := range user.Domain {
			fixed = fixed || g.ID == z.ID && g.Permissions != "read_write"
		}
		if !fixed {
			out = append(out, strings.ToLower(z.Domain))
		}
	}
	return out, nil
}

// path finds the number under which Akamai keeps a domain. One that is switched off counts only where off is true.
func (l linodeBook) path(ctx context.Context, zone string, off bool) (string, error) {
	all, err := l.all(ctx)
	if err != nil {
		return "", err
	}
	for _, z := range all {
		if strings.EqualFold(z.Domain, zone) && (off || z.Status != "disabled") {
			return "/domains/" + strconv.FormatInt(z.ID, 10) + "/records", nil
		}
	}
	return "", linodeBookGone()
}

type linodeBookLine struct {
	ID     int64  `json:"id,omitempty"`
	Type   string `json:"type"`
	Name   string `json:"name"` // "" is the domain itself
	Target string `json:"target"`
	TTL    int    `json:"ttl_sec,omitempty"` // none is the default of the domain
}

func (l linodeBook) records(ctx context.Context, zone, name string) ([]record, error) {
	path, err := l.path(ctx, zone, false)
	if err != nil {
		return nil, err
	}
	return l.read(ctx, path, zone, name)
}

func (l linodeBook) read(ctx context.Context, path, zone, name string) (out []record, err error) {
	all, err := linodeBookList[linodeBookLine](ctx, l, path)
	for _, x := range all {
		r := record{Type: x.Type, Name: full(zone, x.Name), Value: x.Target, TTL: x.TTL, id: strconv.FormatInt(x.ID, 10)}
		if !strings.EqualFold(r.Name, name) {
			continue
		}
		switch r.Type {
		case "TXT":
			r.Value = unquoted(r.Value)
		case "CNAME":
			r.Value = strings.TrimSuffix(r.Value, ".")
		case "A", "AAAA":
			r.Value = linodeBookAddress(r.Value)
		default:
			continue
		}
		out = append(out, r)
	}
	return out, err
}

// linodeBookAddress writes an address the short way, so that two ways to write one IPv6 address are the same.
func linodeBookAddress(v string) string {
	if a, err := netip.ParseAddr(v); err == nil {
		return a.String()
	}
	return v
}

// linodeBookLike finds the lines that say what r says.
func linodeBookLike(r record) func(record) bool {
	if r.Type == "A" || r.Type == "AAAA" {
		r.Value = linodeBookAddress(r.Value)
	}
	return r.same
}

// add writes nothing when the line is there already: after an answer that got lost it would stand there twice, and one
// of the two would stay for ever.
func (l linodeBook) add(ctx context.Context, zone string, r record) error {
	path, err := l.path(ctx, zone, false)
	if err != nil {
		return err
	}
	there, err := l.read(ctx, path, zone, r.Name)
	if err != nil || slices.ContainsFunc(there, linodeBookLike(r)) {
		return err
	}
	if r.TTL > 0 {
		r.TTL = max(r.TTL, 300) // their least; they round what lies between their values
	}
	return l.do(ctx, "POST", path, nil, linodeBookLine{Type: r.Type, Name: under(zone, strings.ToLower(r.Name), ""), Target: r.Value, TTL: r.TTL}, nil)
}

// drop also works in a domain that is switched off, or our line would lead somewhere again once it is back.
func (l linodeBook) drop(ctx context.Context, zone string, r record) error {
	path, err := l.path(ctx, zone, true)
	if err != nil {
		return err
	}
	there, err := l.read(ctx, path, zone, r.Name)
	if err != nil {
		return err
	}
	like := linodeBookLike(r)
	for _, x := range there {
		if !like(x) || r.id != "" && r.id != x.id {
			continue
		}
		if err := l.do(ctx, "DELETE", path+"/"+x.id, nil, nil, nil); err != nil && refused(err).Status != http.StatusNotFound {
			return err
		}
		return nil
	}
	return nil
}
