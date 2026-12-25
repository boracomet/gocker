package rent

import (
	"cmp"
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
// All but linodeStepScope belong to every key.
var (
	linodeStepOpen = core.T("Sign in to Cloud Manager, click your name at the top right and choose “API Tokens”.",
		"Cloud Manager'da oturum açın, sağ üstte adınıza tıklayın ve “API Tokens” seçin.")
	linodeStepLabel = core.T("Click “Create a Personal Access Token” and type a label, such as Gocker. Under “Expiry” choose the longest time: when the token has expired, Gocker can no longer delete servers or change names there.",
		"“Create a Personal Access Token” düğmesine tıklayın ve Gocker gibi bir ad yazın. “Expiry” altında en uzun süreyi seçin: token'ın süresi dolunca Gocker orada artık sunucu silemez ve adları değiştiremez.")
	linodeStepScope = core.T("Choose “Read/Write” for Linodes.", "Linodes için “Read/Write” seçin.")
	linodeStepRest  = core.T("Choose “No Access” for everything else.", "Geri kalan her şey için “No Access” seçin.")
	linodeStepCopy  = core.T("Click “Create Token”, copy the token right away and paste it here.", "“Create Token” düğmesine tıklayın, token'ı hemen kopyalayıp buraya yapıştırın.")
)

var linode = &kind{
	ID: "linode", Name: "Akamai Cloud (Linode)",
	Fields: []Field{{ID: "token", Label: core.T("Personal access token", "Kişisel erişim token'ı"), Secret: true,
		Help: core.T("Akamai shows it once, right after you made it.", "Akamai bunu yalnızca bir kez, oluşturduğunuz anda gösterir.")}},
	Make:  "https://cloud.linode.com/profile/tokens",
	Steps: []core.Text{linodeStepOpen, linodeStepLabel, linodeStepScope, linodeStepRest, linodeStepCopy},
	Note: core.T("Akamai bills every started hour, but for most sizes never more than the price of a month. Sizes whose name begins with G8 have no such limit; their month is counted here as 730 hours. A server that is switched off costs the same. G8 sizes also include no traffic, so everything they send costs extra. With the other sizes only traffic beyond the included amount does. If your account makes backups of every new server or has Linode Managed, that costs extra for each server too. A new server is not put behind the default firewall of your account, because visitors might not get through. Volumes and reserved addresses that you add to a server at Akamai, and a snapshot that you take of it there, are never deleted from here: as long as it has any, Gocker does not delete the server and tells you what to do. Automatic backups are deleted together with the server.",
		"Akamai başlayan her saati ücretlendirir, ama çoğu boyutta hiçbir zaman bir aylık fiyattan fazlasını almaz. Adı G8 ile başlayan boyutlarda böyle bir sınır yoktur; onların ayı burada 730 saat olarak hesaplanır. Kapalı bir sunucu da aynı ücrete tabidir. G8 boyutlarına trafik de dahil değildir, bu yüzden gönderdikleri her şey ayrıca ücretlidir. Diğer boyutlarda yalnızca dahil olan miktarı aşan trafik ücretlidir. Hesabınız her yeni sunucuyu yedekliyorsa ya da hesabınızda Linode Managed varsa, bunlar da her sunucu için ayrıca ücretlidir. Yeni sunucu hesabınızın varsayılan güvenlik duvarının arkasına konmaz, çünkü ziyaretçiler oradan geçemeyebilir. Akamai'de bir sunucuya eklediğiniz diskler (volume), ayrılmış adresler ve orada aldığınız anlık görüntü (snapshot) buradan hiçbir zaman silinmez: sunucuda bunlardan biri olduğu sürece Gocker sunucuyu silmez ve ne yapmanız gerektiğini söyler. Otomatik yedekler sunucuyla birlikte silinir."),
	Net:  true,
	Base: "https://api.linode.com/v4",
	open: func(k key, base string, c *http.Client) (company, error) {
		return linodeAPI{&wire{name: "Akamai", base: base, http: c, sign: bearer(strings.TrimSpace(k["token"])), words: linodeWords, means: linodeMeans}}, nil
	},

	names:  linodeNames,
	NSteps: []core.Text{linodeStepOpen, linodeStepLabel, linodeNamesScope, linodeStepRest, linodeStepCopy},
	NNote:  linodeNamesNote,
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
	if err := w.do(ctx, "GET", "/linode/instances", url.Values{"page_size": {"25"}}, nil, nil); err != nil {
		return err
	}
	// "*" stands for everything, and without a list we do not know.
	if strings.Contains(may.got, ":") && !strings.Contains(may.got, "linodes:read_write") {
		return errRights(l.name)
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

	Backups struct{ Enabled bool }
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
	public := map[string]any{"ipv4": map[string]any{"addresses": []any{map[string]any{"address": "auto", "primary": true}}}}
	in := map[string]any{
		"region": w.Place, "type": w.Size, "image": linodeImage(w.System), "label": linodeLabel(w), "tags": []string{w.Mark},
		"authorized_keys": []string{w.Key}, "root_pass": linodePassword(), "booted": true, "backups_enabled": false,
		"metadata":             map[string]string{"user_data": base64.StdEncoding.EncodeToString([]byte(w.Script))},
		"interface_generation": "linode", "network_helper": true,
		"interfaces": []any{map[string]any{"firewall_id": none, "default_route": map[string]bool{"ipv4": true}, "public": public}},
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
	s, err := l.server(ctx, id)
	if err != nil {
		return machine{}, err
	}
	return s.machine(), nil
}

func (l linodeAPI) server(ctx context.Context, id string) (s linodeServer, err error) {
	err = l.do(ctx, "GET", linodePath(id), nil, nil, &s)
	if refused(err).Status == http.StatusNotFound {
		err = errGone
	}
	return s, err
}

func linodePath(id string) string { return "/linode/instances/" + url.PathEscape(id) }

// remove deletes the server. Its disks, automatic backups and usual addresses go with it. Only look decides that it is
// gone.
func (l linodeAPI) remove(ctx context.Context, id string) error {
	s, err := l.server(ctx, id)
	if err == nil && s.Status != "deleting" {
		if err = l.alone(ctx, id); err == nil && s.Backups.Enabled {
			err = l.unsaved(ctx, id)
		}
		if err == nil {
			err = l.delete(ctx, id)
		}
	}
	if err == nil {
		err = until(ctx, func() (bool, error) { _, err := l.look(ctx, id); return false, err })
	}
	if err == errGone {
		return nil
	}
	return err
}

// alone returns an error when something is attached to the server that would stay and go on costing money: a volume, or
// an address that was reserved. We never make these. They may hold what somebody needs and cannot be brought back, so a
// person has to decide.
func (l linodeAPI) alone(ctx context.Context, id string) error {
	volumes, err := linodeList[struct{ Label string }](ctx, l, linodePath(id)+"/volumes")
	if err != nil {
		return err
	}
	var net struct {
		IPv4 struct {
			Public []struct {
				Address  string
				Reserved bool
			}
		}
	}
	if err := l.do(ctx, "GET", linodePath(id)+"/ips", nil, nil, &net); err != nil {
		return err
	}
	var names []string
	for _, v := range volumes {
		names = append(names, v.Label)
	}
	for _, a := range net.IPv4.Public {
		if a.Reserved {
			names = append(names, a.Address)
		}
	}
	if len(names) == 0 {
		return nil
	}
	return core.Conflict("server_has_more", core.Tf("At Akamai, volumes or reserved addresses are attached to this server, and they would go on costing money without it: %s. Delete them there if nobody needs them, and try again. To keep them, delete the server there instead and then try again here.",
		"Akamai'de bu sunucuya bağlı diskler (volume) ya da ayrılmış adresler var ve bunlar sunucu olmadan da ücretlendirilmeye devam eder: %s. Kimsenin ihtiyacı yoksa bunları orada silin ve yeniden deneyin. Saklamak istiyorsanız bunun yerine sunucuyu orada silin, sonra burada yeniden deneyin.", strings.Join(names, ", ")))
}

// unsaved returns an error when somebody took a snapshot of the server by hand. It lies among the backups, and the
// company deletes those together with the server.
func (l linodeAPI) unsaved(ctx context.Context, id string) error {
	type snapshot struct{ Label string }
	var a struct {
		Snapshot struct {
			Current *snapshot
			Making  *snapshot `json:"in_progress"`
		}
	}
	if err := l.do(ctx, "GET", linodePath(id)+"/backups", nil, nil, &a); err != nil {
		return err
	}
	s := cmp.Or(a.Snapshot.Current, a.Snapshot.Making)
	if s == nil {
		return nil
	}
	return core.Conflict("server_has_snapshot", core.Tf("Somebody took a snapshot of this server at Akamai (%s). Akamai would delete it together with the server, so nothing was deleted. If you still need it, restore it to another server there. Then cancel the backups of this server there and try again.",
		"Biri Akamai'de bu sunucunun anlık görüntüsünü (snapshot) almış (%s). Akamai onu sunucuyla birlikte silerdi, bu yüzden hiçbir şey silinmedi. Hâlâ gerekiyorsa onu orada başka bir sunucuya geri yükleyin. Sonra bu sunucunun yedeklemesini orada iptal edin ve yeniden deneyin.", cmp.Or(s.Label, "snapshot")))
}

// delete waits as long as the company is busy with the server, for example while it is still being made.
func (l linodeAPI) delete(ctx context.Context, id string) error {
	return until(ctx, func() (bool, error) {
		err := l.do(ctx, "DELETE", linodePath(id), nil, nil, nil)
		switch no := refused(err); {
		case no.Status == http.StatusNotFound:
			return true, nil
		case no.Status == http.StatusBadRequest && strings.Contains(strings.ToLower(no.Said), "busy"):
			return false, nil
		}
		return true, err
	})
}
