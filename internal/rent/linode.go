package rent

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/boracomet/gocker/internal/core"
)

// linode is built from https://techdocs.akamai.com/linode-api/reference and the OpenAPI description on its pages.
var linode = &kind{
	ID: "linode", Name: "Akamai Cloud (Linode)",
	Fields: []Field{{ID: "token", Label: core.T("Personal access token", "Kişisel erişim token'ı"), Secret: true,
		Help: core.T("Akamai shows it once, right after you made it.", "Akamai bunu yalnızca bir kez, oluşturduğunuz anda gösterir.")}},
	Make: "https://cloud.linode.com/profile/tokens",
	Steps: []core.Text{
		core.T("Sign in to Cloud Manager, click your name at the top right and choose “API Tokens”.",
			"Cloud Manager'da oturum açın, sağ üstte adınıza tıklayın ve “API Tokens” seçin."),
		core.T("Click “Create a Personal Access Token” and type a label, such as Gocker. Under “Expiry” choose the longest time: when the token has expired, servers can no longer be deleted from here.",
			"“Create a Personal Access Token” düğmesine tıklayın ve Gocker gibi bir ad yazın. “Expiry” altında en uzun süreyi seçin: token'ın süresi dolunca sunucular artık buradan silinemez."),
		core.T("Choose “Read/Write” for Linodes, Volumes and IPs, and “No Access” for everything else. Volumes and IPs are needed so that nothing that costs money stays behind when a server is deleted.",
			"Linodes, Volumes ve IPs için “Read/Write”, geri kalan her şey için “No Access” seçin. Volumes ve IPs, bir sunucu silindiğinde geride ücretli bir şey kalmaması için gereklidir."),
		core.T("Click “Create Token”, copy the token right away and paste it here.", "“Create Token” düğmesine tıklayın, token'ı hemen kopyalayıp buraya yapıştırın."),
	},
	Note: core.T("Akamai bills every started hour, but for most sizes never more than the price of a month. Sizes whose name begins with G8 have no such limit; their month is counted here as 730 hours. They also include no traffic, so everything they send costs extra. With the other sizes only traffic beyond the included amount does. If your account makes backups of every new server, those cost extra too. A new server is not put behind the default firewall of your account, because visitors might not get through. When you delete a server here, the volumes and reserved addresses attached to it are deleted with it. Images you made of it stay.",
		"Akamai başlayan her saati ücretlendirir, ama çoğu boyutta hiçbir zaman bir aylık fiyattan fazlasını almaz. Adı G8 ile başlayan boyutlarda böyle bir sınır yoktur; onların ayı burada 730 saat olarak hesaplanır. Bu boyutlara trafik de dahil değildir, bu yüzden gönderdikleri her şey ayrıca ücretlidir. Diğer boyutlarda yalnızca dahil olan miktarı aşan trafik ücretlidir. Hesabınız her yeni sunucuyu yedekliyorsa bu yedekler de ayrıca ücretlidir. Yeni sunucu hesabınızın varsayılan güvenlik duvarının arkasına konmaz, çünkü ziyaretçiler oradan geçemeyebilir. Bir sunucuyu buradan sildiğinizde ona bağlı diskler (volume) ve ayrılmış adresler de onunla birlikte silinir. Ondan oluşturduğunuz imajlar kalır."),
	Net:  true,
	Base: "https://api.linode.com/v4",
	open: func(k key, base string, c *http.Client) (company, error) {
		return linodeAPI{&wire{name: "Akamai", base: base, http: c, sign: bearer(strings.TrimSpace(k["token"])), words: linodeWords, means: linodeMeans}}, nil
	},
}

type linodeAPI struct{ *wire }

// linodeWords returns the field that is wrong as the code, because the company has no codes.
func linodeWords(_ int, body []byte) (code, said string) {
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

func linodeMeans(status int, _, said string) *core.Error {
	said = strings.ToLower(said)
	has := func(word string) bool { return strings.Contains(said, word) }
	switch {
	case status == http.StatusUnauthorized && has("not authorized"): // the token is right, but has no rights here
		return errRights("Akamai")
	case status == http.StatusBadRequest && (has("limit") || has("quota")) && (has("account") || has("ipv4")):
		return errLimit("Akamai")
	}
	return nil
}

// linodeList reads all pages of a list.
func linodeList[T any](ctx context.Context, l linodeAPI, path string) (all []T, err error) {
	for page := 1; ; page++ {
		var a struct {
			Data  []T
			Pages int
		}
		if err := l.do(ctx, "GET", path, url.Values{"page": {strconv.Itoa(page)}, "page_size": {"500"}}, nil, &a); err != nil {
			return nil, err
		}
		if all = append(all, a.Data...); page >= a.Pages {
			return all, nil
		}
	}
}

// linodeScopes notes what the token may do. The company says it in a header of every answer.
type linodeScopes struct {
	next http.RoundTripper
	got  string
}

func (s *linodeScopes) RoundTrip(r *http.Request) (*http.Response, error) {
	res, err := s.next.RoundTrip(r)
	if err == nil {
		s.got = res.Header.Get("X-OAuth-Scopes")
	}
	return res, err
}

func (l linodeAPI) check(ctx context.Context) error {
	c, w := *l.http, *l.wire
	may := &linodeScopes{next: c.Transport}
	if may.next == nil {
		may.next = http.DefaultTransport
	}
	c.Transport, w.http = may, &c
	// The other two as well: a user with less rights than the token could open a server here, but never delete it whole.
	for _, path := range []string{"/linode/instances", "/volumes", "/networking/reserved/ips"} {
		if err := w.do(ctx, "GET", path, url.Values{"page_size": {"25"}}, nil, nil); err != nil {
			return err
		}
	}
	for _, need := range []string{"linodes:read_write", "volumes:read_write", "ips:read_write"} {
		// "*" stands for everything, and without a list we do not know.
		if strings.Contains(may.got, ":") && !strings.Contains(may.got, need) {
			return errRights(l.name)
		}
	}
	return nil
}

type linodePrice struct {
	ID              string // the region, where it has a price of its own
	Hourly, Monthly json.Number
}

func (p linodePrice) price() (Price, bool) {
	month, err := p.Monthly.Float64()
	if err != nil { // billed by the hour only
		month, err = p.Hourly.Float64()
		month *= 730
	}
	return Price{Month: strconv.FormatFloat(month, 'f', 2, 64), Hour: p.Hourly.String()}, err == nil
}

// linodeClasses are the families for general use, and whether their cores belong to one server alone. The others carry
// graphics or video cards.
var linodeClasses = map[string]bool{"nanode": false, "standard": false, "dedicated": true, "premium": true, "highmem": true}

type linodeFree struct {
	Region, Plan string
	Available    bool
}

func (l linodeAPI) offers(ctx context.Context) (o Offers, err error) {
	o.Currency = "USD" // the only one there, no answer names it
	regions, err := linodeList[struct {
		ID, Label, Country, Status string
		Site                       string `json:"site_type"`
		Capabilities               []string
	}](ctx, l, "/regions")
	if err != nil {
		return o, err
	}
	known := map[string]bool{}
	for _, r := range regions {
		// Without the metadata service the script would never arrive.
		if r.Status == "ok" && r.Site == "core" && slices.Contains(r.Capabilities, "Linodes") && slices.Contains(r.Capabilities, "Metadata") {
			country := strings.ToUpper(r.Country)
			known[r.ID] = true
			o.Places = append(o.Places, Place{ID: r.ID, Name: strings.TrimSuffix(r.Label, ", "+country), Country: country})
		}
	}
	free, err := linodeList[linodeFree](ctx, l, "/regions/availability")
	if err != nil {
		return o, err
	}
	places := map[string][]string{} // by size
	for _, f := range free {
		if f.Available && known[f.Region] {
			places[f.Plan] = append(places[f.Plan], f.Region)
		}
	}
	types, err := linodeList[struct {
		ID, Label, Class, Successor string
		VCPUs                       int
		Memory, Disk                int64 // MB
		GPUs                        int
		Cards                       int `json:"accelerated_devices"`
		Price                       linodePrice
		Regions                     []linodePrice `json:"region_prices"`
	}](ctx, l, "/linode/types")
	if err != nil {
		return o, err
	}
	for _, t := range types {
		own, general := linodeClasses[t.Class]
		if !general || t.GPUs > 0 || t.Cards > 0 || t.Successor != "" { // a size with a successor is of an old family
			continue
		}
		s := Size{ID: t.ID, Name: t.Label, Cores: t.VCPUs, Memory: t.Memory << 20, Disk: t.Disk << 20, Arch: "amd64", Own: own, Prices: map[string]Price{}}
		for _, at := range places[t.ID] {
			p := t.Price
			if i := slices.IndexFunc(t.Regions, func(r linodePrice) bool { return r.ID == at }); i >= 0 {
				p = t.Regions[i]
			}
			if price, ok := p.price(); ok {
				s.Prices[at] = price
			}
		}
		o.Sizes = append(o.Sizes, s)
	}
	public := *l.wire
	public.sign = nil // with a key, this list takes a right the key does not have. Without one it holds the public images
	images, err := linodeList[struct {
		ID, Vendor, Status string
		Deprecated         bool
		Capabilities       []string
	}](ctx, linodeAPI{&public}, "/images")
	if err != nil {
		return o, err
	}
	for _, i := range images {
		vendor := strings.ToLower(i.Vendor)
		id := systemID(vendor, strings.TrimPrefix(i.ID, "linode/"+vendor))
		if id != "" && i.ID == linodeImage(id) && !i.Deprecated && i.Status == "available" && slices.Contains(i.Capabilities, "cloud-init") {
			o.Systems = append(o.Systems, System{ID: id, Name: systemName(id)})
		}
	}
	return o, nil
}

func linodeImage(system string) string { return "linode/" + strings.Replace(system, "-", "", 1) }

type linodeServer struct {
	ID     int64
	Status string
	IPv4   []string
	Tags   []string
}

func (s linodeServer) machine() machine {
	m := machine{ID: strconv.FormatInt(s.ID, 10), Running: s.Status == "running"}
	for _, ip := range s.IPv4 {
		if a, err := netip.ParseAddr(ip); err == nil && !a.IsPrivate() {
			m.Address = ip
			break
		}
	}
	return m
}

// linodeLabel makes a name the company takes. It can be there only once in an account, so that the company itself
// refuses a second server for the same order.
func linodeLabel(w wish) string {
	name := w.Name
	for strings.Contains(name, "--") {
		name = strings.ReplaceAll(name, "--", "-")
	}
	if name = strings.Trim(name, "-"); len(name) < 3 {
		return w.Mark
	}
	return name
}

func (l linodeAPI) create(ctx context.Context, w wish) (machine, error) {
	const none = -1 // no firewall. Left out, the default one of the account would be used, which may close 80 and 443
	in := map[string]any{
		"region": w.Place, "type": w.Size, "image": linodeImage(w.System), "label": linodeLabel(w), "tags": []string{w.Mark},
		"authorized_keys": []string{w.Key}, "root_pass": linodePassword(), "booted": true, "backups_enabled": false,
		"metadata":             map[string]string{"user_data": base64.StdEncoding.EncodeToString([]byte(w.Script))},
		"interface_generation": "linode", "network_helper": true,
		"interfaces": []any{map[string]any{"firewall_id": none, "default_route": map[string]bool{"ipv4": true}, "public": map[string]any{}}},
	}
	var s linodeServer
	err := l.do(ctx, "POST", "/linode/instances", nil, in, &s)
	if no := refused(err); no.Status == http.StatusBadRequest && strings.Contains(strings.ToLower(no.Code+no.Said), "interface") {
		// An account can be set to the older kind of network. This was a clear no, so there is no server yet.
		delete(in, "interfaces")
		delete(in, "network_helper")
		in["interface_generation"], in["firewall_id"] = "legacy_config", none
		err = l.do(ctx, "POST", "/linode/instances", nil, in, &s)
	}
	if refused(err).Status == http.StatusBadRequest && l.soldOut(ctx, w) {
		return machine{}, errSoldOut(l.name).With(err)
	}
	if err != nil {
		return machine{}, err
	}
	if s.ID == 0 {
		return machine{}, errAway(l.name)
	}
	return s.machine(), nil
}

// linodePassword is for root. Nobody ever learns it: the key is the way in.
func linodePassword() string { return rand.Text() + "-7-" + strings.ToLower(rand.Text()) }

// soldOut asks after a refusal, because the words of the company for it are written down nowhere.
func (l linodeAPI) soldOut(ctx context.Context, w wish) bool {
	var all []linodeFree
	err := l.do(ctx, "GET", "/regions/"+url.PathEscape(w.Place)+"/availability", nil, nil, &all)
	return err == nil && slices.ContainsFunc(all, func(f linodeFree) bool { return f.Plan == w.Size && !f.Available })
}

func (l linodeAPI) find(ctx context.Context, mark string) (out []machine, err error) {
	all, err := linodeList[linodeServer](ctx, l, "/linode/instances")
	for _, s := range all {
		if slices.Contains(s.Tags, mark) {
			out = append(out, s.machine())
		}
	}
	return out, err
}

func (l linodeAPI) look(ctx context.Context, id string) (machine, error) {
	var s linodeServer
	err := l.do(ctx, "GET", "/linode/instances/"+url.PathEscape(id), nil, nil, &s)
	if refused(err).Status == http.StatusNotFound {
		err = errGone
	}
	if err != nil {
		return machine{}, err
	}
	return s.machine(), nil
}

// linodeThing goes on costing money when its server is gone: a volume, or an address that was reserved.
type linodeThing struct {
	ID      int64
	Address string
	Tags    []string
	Server  int64 `json:"linode_id"` // 0 = none
}

func (t linodeThing) of(id string) bool { return strconv.FormatInt(t.Server, 10) == id }

func (t linodeThing) volume() string { return "/volumes/" + strconv.FormatInt(t.ID, 10) }

// remove deletes the server first. Its disks, backups and usual addresses go with it, but its volumes are only
// detached, and then nobody could tell any more whose they were. So they get a tag before, and a second try finds them
// after an interruption.
func (l linodeAPI) remove(ctx context.Context, id string) error {
	tag := "gocker-server-" + id
	_, err := l.look(ctx, id)
	if err == nil {
		err = l.removeServer(ctx, id, tag)
	}
	if err != nil && err != errGone {
		return err
	}
	return until(ctx, func() (bool, error) { return l.sweep(ctx, id, tag) })
}

func (l linodeAPI) removeServer(ctx context.Context, id, tag string) error {
	volumes, err := linodeList[linodeThing](ctx, l, "/volumes")
	if err != nil {
		return err
	}
	for _, v := range volumes {
		had := slices.Contains(v.Tags, tag)
		if v.of(id) == had {
			continue
		}
		tags := append(v.Tags, tag)
		if had { // somebody took it off the server to keep it, after a try that did not work
			tags = slices.DeleteFunc(v.Tags, func(x string) bool { return x == tag })
		}
		if err := l.settle(ctx, "PUT", v.volume(), map[string]any{"tags": tags}); err != nil {
			return err
		}
	}
	addresses, err := linodeList[linodeThing](ctx, l, "/networking/reserved/ips")
	if err != nil {
		return err
	}
	for _, a := range addresses {
		if !a.of(id) {
			continue
		}
		// It stays on the server as a usual address, which goes with it.
		if err := l.settle(ctx, "DELETE", "/networking/reserved/ips/"+url.PathEscape(a.Address), nil); err != nil {
			return err
		}
	}
	if err := l.settle(ctx, "DELETE", "/linode/instances/"+url.PathEscape(id), nil); err != nil {
		return err
	}
	return until(ctx, func() (bool, error) { _, err := l.look(ctx, id); return false, err })
}

// sweep deletes the volumes with the tag of a server that is gone, and tells whether none is left. What was attached to
// another server in the meantime belongs there now.
func (l linodeAPI) sweep(ctx context.Context, id, tag string) (bool, error) {
	volumes, err := linodeList[linodeThing](ctx, l, "/volumes")
	if err != nil {
		return false, err
	}
	done := true
	for _, v := range volumes {
		switch {
		case !slices.Contains(v.Tags, tag):
		case v.of(id):
			done = false // not detached yet
		case v.Server == 0:
			if err := l.settle(ctx, "DELETE", v.volume(), nil); err != nil {
				return false, err
			}
		}
	}
	return done, nil
}

// settle sends a request until nothing else is under way that keeps the company from doing it. What is gone needs no
// change any more.
func (l linodeAPI) settle(ctx context.Context, method, path string, in any) error {
	return until(ctx, func() (bool, error) {
		err := l.do(ctx, method, path, nil, in, nil)
		no := refused(err)
		if no.Status == http.StatusNotFound {
			return true, nil
		}
		if no.Status == http.StatusBadRequest && strings.Contains(strings.ToLower(no.Said), "busy") {
			return false, nil
		}
		return true, err
	})
}
