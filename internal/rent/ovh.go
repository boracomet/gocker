package rent

import (
	"cmp"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math/big"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

// ovh is built from the guides on https://docs.ovhcloud.com, the description of the API behind its console
// (https://api.eu.ovhcloud.com/1.0/cloud.json) and the public price list (/order/catalog/public/cloud).
var ovh = &kind{
	ID: "ovh", Name: "OVHcloud",
	Fields: []Field{
		{ID: "app", Label: core.T("Application key", "Application key"), Example: "7kbG7Bk7S9Nt7ZSV",
			Help: core.T("The first of the three keys, also called AK.", "Üç anahtarın ilki, AK diye de geçer.")},
		{ID: "secret", Label: core.T("Application secret", "Application secret"), Secret: true,
			Help: core.T("The second key, also called AS.", "İkinci anahtar, AS diye de geçer.")},
		{ID: "consumer", Label: core.T("Consumer key", "Consumer key"), Secret: true,
			Help: core.T("The third key, also called CK.", "Üçüncü anahtar, CK diye de geçer.")},
		{ID: "project", Label: core.T("Project ID", "Proje kimliği (Project ID)"), Example: "0123456789abcdef0123456789abcdef",
			Help: core.T("The Public Cloud project in which the servers stand.", "Sunucuların içinde duracağı Public Cloud projesi.")},
		{ID: "where", Label: core.T("Where your account is", "Hesabınızın yeri"), Example: "eu",
			Help: core.T("Type eu for Europe, ca for Canada and Asia, or us for the United States.", "Avrupa için eu, Kanada ve Asya için ca, Amerika Birleşik Devletleri için us yazın.")},
	},
	Make: "https://api.eu.ovhcloud.com/createToken/?GET=/me&GET=/cloud/project/*&GET=/cloud/project/*/*" +
		"&POST=/cloud/project/*/instance&POST=/cloud/project/*/sshkey&PUT=/cloud/project/*/volume/*" +
		"&DELETE=/cloud/project/*/instance/*&DELETE=/cloud/project/*/volume/*&DELETE=/cloud/project/*/snapshot/*" +
		"&DELETE=/cloud/project/*/region/*/floatingip/*&DELETE=/cloud/project/*/region/*/volumeBackup/*&DELETE=/cloud/project/*/region/*/workflow/backup/*",
	Steps: []core.Text{
		core.T("In the OVHcloud Console, open “Public Cloud” and a project that has a way to pay. A new project just for this is best. Click the project selector at the top of the menu on the left, then the copy icon in the row of your project: that is the project ID.",
			"OVHcloud Console'da “Public Cloud” bölümünü ve ödeme yöntemi olan bir projeyi açın. En iyisi yalnızca bunun için yeni bir projedir. Soldaki menünün üstündeki proje seçiciye, sonra projenizin satırındaki kopyalama simgesine tıklayın: proje kimliği budur."),
		core.T("Open the page for making the keys and sign in. If your account is in Canada, Asia or the United States, first write ca or us in place of eu in its address.",
			"Anahtarların oluşturulduğu sayfayı açıp oturum açın. Hesabınız Kanada, Asya ya da Amerika Birleşik Devletleri'ndeyse önce adresteki eu yerine ca ya da us yazın."),
		core.T("The rights are filled in already. If the keys should reach only this one project, write its ID in place of the first * in every line.",
			"İzinler önceden doldurulmuştur. Anahtarlar yalnızca bu projeye erişsin istiyorsanız her satırdaki ilk * yerine proje kimliğini yazın."),
		core.T("Type a name, such as Gocker, and choose how long the keys work. After that time Gocker can no longer delete your servers either. Then click “Create keys”.",
			"Gocker gibi bir ad yazın ve anahtarların ne kadar süre çalışacağını seçin. Bu süre dolunca Gocker artık sunucularınızı da silemez. Ardından “Create keys” düğmesine tıklayın."),
		core.T("Copy the three keys right away and paste them here.", "Üç anahtarı hemen kopyalayıp buraya yapıştırın."),
	},
	Note: core.T("OVHcloud bills by the second until the server is deleted, also while it is stopped. The price of a month is that of 730 hours. At places in Asia and Australia, outgoing traffic beyond a limit costs extra. When you delete a server here, its volumes, backups, snapshots and Floating IPs at OVHcloud are deleted with it. A Gateway and an Additional IP do not belong to one server alone: they stay, and cost money, until you end them there.",
		"OVHcloud sunucu silinene kadar saniye başına ücret alır, sunucu durdurulmuşken de. Aylık fiyat 730 saatin fiyatıdır. Asya ve Avustralya'daki yerlerde sınırı aşan giden trafik ayrıca ücretlidir. Bir sunucuyu buradan sildiğinizde OVHcloud'daki diskleri (volume), yedekleri, anlık görüntüleri (snapshot) ve Floating IP'leri de onunla birlikte silinir. Gateway ve Additional IP tek bir sunucuya ait değildir: orada sonlandırana kadar kalır ve ücretli olmaya devam eder."),
	Net:  true,
	Base: "https://api.eu.ovhcloud.com/1.0",
	open: openOVH,
}

const (
	ovhOwner  = "gocker-server " // and the ID of a server: the description of a volume that has to go with it
	ovhNobody = "00000000-0000-0000-0000-000000000000"
)

type ovhAPI struct {
	*wire
	open    *wire // for what anybody may read
	project string
}

func openOVH(k key, base string, c *http.Client) (company, error) {
	part := func(id string) string { return strings.TrimSpace(k[id]) }
	where := strings.ToLower(part("where"))
	if where != "eu" && where != "ca" && where != "us" {
		return nil, core.Bad("where", "bad_place_of_account", core.T("Type eu, ca or us, depending on where your OVHcloud account is.", "OVHcloud hesabınızın yerine göre eu, ca ya da us yazın."))
	}
	base = strings.Replace(base, "//api.eu.", "//api."+where+".", 1)
	o := ovhAPI{open: &wire{name: "OVHcloud", base: base, http: c, words: ovhWords, means: ovhMeans}}
	signed := *o.open
	signed.sign = o.signer(part("app"), part("secret"), part("consumer"))
	o.wire, o.project = &signed, "/cloud/project/"+url.PathEscape(part("project"))
	return o, nil
}

// signer signs with the time of the company, because it refuses a signature when the clock of this machine is wrong.
func (o ovhAPI) signer(app, secret, consumer string) func(*http.Request, []byte) error {
	var mu sync.Mutex
	var known bool
	var ahead time.Duration
	return func(r *http.Request, body []byte) error {
		mu.Lock()
		defer mu.Unlock()
		if !known {
			var now int64
			if err := o.open.do(r.Context(), "GET", "/auth/time", nil, nil, &now); err != nil {
				return err
			}
			ahead, known = time.Until(time.Unix(now, 0)), true
		}
		at := strconv.FormatInt(time.Now().Add(ahead).Unix(), 10)
		sum := sha1.Sum([]byte(strings.Join([]string{secret, consumer, r.Method, r.URL.String(), string(body), at}, "+")))
		r.Header.Set("X-Ovh-Application", app)
		r.Header.Set("X-Ovh-Consumer", consumer)
		r.Header.Set("X-Ovh-Timestamp", at)
		r.Header.Set("X-Ovh-Signature", "$1$"+hex.EncodeToString(sum[:]))
		return nil
	}
}

func ovhWords(_ int, body []byte) (code, said string) {
	var a struct{ Class, ErrorCode, Message string }
	_ = json.Unmarshal(body, &a) // what is no JSON has no words
	return cmp.Or(a.ErrorCode, a.Class), a.Message
}

// ovhMeans goes by the words, because the company answers 403 "Client::Forbidden" to a wrong key, to a missing right
// and to much else.
func ovhMeans(status int, code, said string) *core.Error {
	low := strings.ToLower(code + " " + said)
	has := func(words ...string) bool {
		return slices.ContainsFunc(words, func(w string) bool { return strings.Contains(low, w) })
	}
	switch {
	case status == http.StatusTooManyRequests || status >= 500 || status < 400:
		return nil
	case has("granted"):
		return errRights("OVHcloud")
	case has("application key", "credential", "signature"):
		return errKey("OVHcloud")
	case has("quota"):
		return errLimit("OVHcloud")
	case has("no valid host", "not enough hosts", "out of stock"):
		return errSoldOut("OVHcloud")
	case status == http.StatusForbidden && said != "":
		return errRefused("OVHcloud", said)
	}
	return nil
}

// check looks at the project. Then it orders a server without saying which, and deletes one that cannot exist: nothing
// can come of either, but a key without the right to do it is refused before anybody looks at what is asked.
func (o ovhAPI) check(ctx context.Context) error {
	var p struct{ Status, PlanCode string }
	err := o.do(ctx, "GET", o.project, nil, nil, &p)
	switch {
	case refused(err).Status == http.StatusNotFound:
		return core.Bad("project", "project_unknown", core.T("This OVHcloud account has no project with this ID. Copy the project ID again.", "Bu OVHcloud hesabında bu kimlikle bir proje yok. Proje kimliğini yeniden kopyalayın.")).With(err)
	case err != nil:
		return err
	case p.PlanCode == "project.discovery":
		return errUnpaid(o.name)
	case p.Status != "ok":
		return core.Conflict("project_closed", core.T("OVHcloud says that this project is not active. Open it there and see what it needs.", "OVHcloud bu projenin etkin olmadığını söylüyor. Orada açıp neye ihtiyacı olduğuna bakın."))
	}
	if _, err := o.subsidiary(ctx); err != nil {
		return err
	}
	for _, try := range [][2]string{{"POST", "/instance"}, {"DELETE", "/instance/" + ovhNobody}} {
		var in any
		if try[0] == "POST" {
			in = struct{}{}
		}
		err := o.do(ctx, try[0], o.project+try[1], nil, in, nil)
		if s := refused(err).Status; err != nil && s != http.StatusBadRequest && s != http.StatusNotFound {
			return err
		}
	}
	return nil
}

// subsidiary is the part of the company the account belongs to. Each has a price list and a currency of its own.
func (o ovhAPI) subsidiary(ctx context.Context) (string, error) {
	var me struct{ OvhSubsidiary string }
	err := o.do(ctx, "GET", "/me", nil, nil, &me)
	return me.OvhSubsidiary, err
}

type ovhPlan struct {
	PlanCode      string
	AddonFamilies []struct {
		Name   string
		Addons []string
	}
	Pricings []struct {
		IntervalUnit string
		Price        int64 // of an hour, in units of 0.00000001
	}
	Blobs json.RawMessage
}

type ovhCatalog struct {
	Locale struct{ CurrencyCode, Subsidiary string }
	Addons []ovhPlan
	plans  map[string]ovhPlan
}

func (o ovhAPI) catalog(ctx context.Context, subsidiary string) (c ovhCatalog, err error) {
	// Some countries share the list of another one, and are given an old copy of it which has no prices for addresses and
	// disks. It names the country whose list it is.
	for range 2 {
		c = ovhCatalog{}
		if err := o.open.do(ctx, "GET", "/order/catalog/public/cloud", url.Values{"ovhSubsidiary": {subsidiary}}, nil, &c); err != nil {
			return c, err
		}
		if c.Locale.Subsidiary == "" || c.Locale.Subsidiary == subsidiary {
			break
		}
		subsidiary = c.Locale.Subsidiary
	}
	c.plans = map[string]ovhPlan{}
	for _, p := range c.Addons {
		c.plans[p.PlanCode] = p
	}
	return c, nil
}

// hour is the price of an hour, 0 when it is not known: what is not for sale yet stands in the list with a zero.
func (c ovhCatalog) hour(code string) int64 {
	p := c.plans[code]
	if len(p.Pricings) != 1 || p.Pricings[0].IntervalUnit != "hour" && p.Pricings[0].IntervalUnit != "none" {
		return 0
	}
	return p.Pricings[0].Price
}

// size returns a size and the price of an hour with its disk and address, 0 when it is not offered here. Only the
// families that the company itself files under general purpose, processor, memory and discovery count, as long as they
// are not marked as old. That leaves out graphics cards, bare metal, fast disks and Windows. The company has no arm64.
func (c ovhCatalog) size(flavor, code string) (s Size, price int64) {
	p := c.plans[code]
	var b struct {
		Tags       []string
		Commercial struct{ BrickSubtype string }
		Technical  struct {
			Name    string
			CPU     struct{ Cores int }
			Memory  struct{ Size float64 }
			OS      struct{ Family string }
			Storage struct{ Disks []struct{ Capacity int64 } }
		}
	}
	if len(p.Blobs) == 0 || json.Unmarshal(p.Blobs, &b) != nil {
		return s, 0
	}
	t, family := b.Technical, b.Commercial.BrickSubtype
	if t.Name != flavor || t.OS.Family != "linux" || len(t.Storage.Disks) != 1 || !slices.Contains(b.Tags, "active") ||
		!slices.Contains([]string{"general-purpose", "cpu", "ram", "discovery"}, family) {
		return s, 0
	}
	disk := t.Storage.Disks[0].Capacity
	server, storage, known := c.hour(code), int64(0), false
	for _, f := range p.AddonFamilies {
		if f.Name == "local-storage" && len(f.Addons) == 1 {
			storage = c.hour(f.Addons[0]) * disk
			known = storage > 0 || strings.Contains(f.Addons[0], "-free-")
		}
	}
	// The address costs the same as a Floating IP, and some lists have only the price of that one.
	address := cmp.Or(c.hour("publicip.ip.hour.consumption"), c.hour("floatingip.floatingip.hour.consumption"))
	if server == 0 || address == 0 || !known {
		return s, 0
	}
	return Size{ID: flavor, Name: flavor, Cores: t.CPU.Cores, Memory: int64(t.Memory.Size * gb), Disk: disk * gb, Arch: "amd64",
		Own: family != "discovery", Prices: map[string]Price{}}, server + address + storage
}

func ovhMoney(units int64) string {
	whole, rest, _ := strings.Cut(big.NewRat(units, 100000000).FloatString(8), ".")
	rest = strings.TrimRight(rest, "0")
	return whole + "." + rest + strings.Repeat("0", max(0, 2-len(rest)))
}

type ovhFlavor struct {
	ID, Name, Region, OSType string
	Available                bool
	Quota                    int // how many more of them the account may have
	PlanCodes                struct{ Hourly string }
}

func (o ovhAPI) offers(ctx context.Context) (out Offers, err error) {
	subsidiary, err := o.subsidiary(ctx)
	if err != nil {
		return out, err
	}
	list, err := o.catalog(ctx, subsidiary)
	if err != nil {
		return out, err
	}
	var flavors []ovhFlavor
	if err := o.do(ctx, "GET", o.project+"/flavor", nil, nil, &flavors); err != nil {
		return out, err
	}
	images, err := o.images(ctx, "")
	if err != nil {
		return out, err
	}
	out.Currency = list.Locale.CurrencyCode
	sizes, used, full := map[string]Size{}, map[string]bool{}, false
	for _, f := range flavors {
		s, price := list.size(f.Name, f.PlanCodes.Hourly)
		if price == 0 || !f.Available || len(images[f.Region]) == 0 {
			continue
		}
		if f.Quota < 1 {
			full = true
			continue
		}
		if sizes[f.Name].ID == "" {
			sizes[f.Name] = s
		}
		sizes[f.Name].Prices[f.Region] = Price{Month: ovhMoney(price * 730), Hour: ovhMoney(price)}
		used[f.Region] = true
	}
	if full && len(sizes) == 0 {
		return out, errLimit(o.name)
	}
	if out.Places, err = o.places(ctx, used); err != nil {
		return out, err
	}
	everywhere := map[string]int{} // a system → at how many places it is there
	for _, p := range out.Places {
		for id := range images[p.ID] {
			if everywhere[id]++; everywhere[id] == len(out.Places) {
				out.Systems = append(out.Systems, System{ID: id, Name: systemName(id)})
			}
		}
	}
	for _, s := range sizes {
		for at := range s.Prices {
			if !slices.ContainsFunc(out.Places, func(p Place) bool { return p.ID == at }) {
				delete(s.Prices, at)
			}
		}
		out.Sizes = append(out.Sizes, s)
	}
	slices.SortFunc(out.Sizes, func(a, b Size) int { return strings.Compare(a.ID, b.ID) })
	return out, nil
}

// ovhCities says what the short names of the company stand for.
var ovhCities = map[string]string{"GRA": "Gravelines", "RBX": "Roubaix", "SBG": "Strasbourg", "PAR": "Paris", "MIL": "Milan", "DE": "Frankfurt",
	"UK": "London", "WAW": "Warsaw", "BHS": "Beauharnois", "TOR": "Toronto", "SGP": "Singapore", "SYD": "Sydney", "MUM": "Mumbai", "VA": "Virginia", "OR": "Oregon"}

// places asks about each region by itself, because the list has only their names. Local Zones are left out: servers
// there can reach no mail server and lack much of what the others have.
func (o ovhAPI) places(ctx context.Context, used map[string]bool) (out []Place, err error) {
	var mu sync.Mutex
	var wg sync.WaitGroup
	for name := range used {
		wg.Go(func() {
			var r struct{ CountryCode, Status, Type string }
			no := o.do(ctx, "GET", o.project+"/region/"+url.PathEscape(name), nil, nil, &r)
			mu.Lock()
			defer mu.Unlock()
			if no != nil {
				err = no
				return
			}
			if r.Status != "UP" || r.Type == "localzone" {
				return
			}
			p := Place{ID: name, Name: name, Country: strings.ToUpper(r.CountryCode)}
			if p.Country == "UK" {
				p.Country = "GB"
			}
			for part := range strings.SplitSeq(name, "-") {
				if city := ovhCities[strings.TrimRight(part, "0123456789")]; city != "" {
					p.Name = city + " (" + name + ")"
				}
			}
			out = append(out, p)
		})
	}
	wg.Wait()
	return out, err
}

// images returns the ID of the newest image of every system, by region.
func (o ovhAPI) images(ctx context.Context, region string) (map[string]map[string]string, error) {
	q := url.Values{"osType": {"linux"}}
	if region != "" {
		q.Set("region", region)
	}
	var all []struct{ ID, Name, Region, Status, Visibility, FlavorType, CreationDate string }
	if err := o.do(ctx, "GET", o.project+"/image", q, nil, &all); err != nil {
		return nil, err
	}
	out, born := map[string]map[string]string{}, map[string]string{}
	for _, i := range all {
		name, version, _ := strings.Cut(i.Name, " ")
		id := systemID(name, version)
		// A type of flavor means that the image is for special machines only.
		if id == "" || i.Name != systemName(id) || i.Status != "active" || i.Visibility != "public" || i.FlavorType != "" || i.CreationDate < born[i.Region+id] {
			continue
		}
		if out[i.Region] == nil {
			out[i.Region] = map[string]string{}
		}
		out[i.Region][id], born[i.Region+id] = i.ID, i.CreationDate
	}
	return out, nil
}

type ovhServer struct {
	ID, Name, Region, Status string
	IPAddresses              []struct {
		IP, Type string
		Version  int
	}
}

func (s ovhServer) machine() machine {
	m := machine{ID: s.ID, Running: s.Status == "ACTIVE"}
	for _, a := range s.IPAddresses {
		if a.Type == "public" && a.Version == 4 && m.Address == "" {
			m.Address = a.IP
		}
	}
	return m
}

// create needs no firewall: the group "default", in which every server stands, lets everything through. The company
// knows no labels for servers, so the mark is the end of the name.
func (o ovhAPI) create(ctx context.Context, w wish) (machine, error) {
	at := url.Values{"region": {w.Place}}
	var flavors []ovhFlavor
	if err := o.do(ctx, "GET", o.project+"/flavor", at, nil, &flavors); err != nil {
		return machine{}, err
	}
	n := slices.IndexFunc(flavors, func(f ovhFlavor) bool { return f.Name == w.Size && f.OSType == "linux" && f.Region == w.Place })
	switch {
	case n < 0 || !flavors[n].Available:
		return machine{}, errSoldOut(o.name)
	case flavors[n].Quota < 1:
		return machine{}, errLimit(o.name)
	}
	images, err := o.images(ctx, w.Place)
	if err != nil {
		return machine{}, err
	}
	image := images[w.Place][w.System]
	if image == "" {
		return machine{}, core.Conflict("system_gone", core.T("OVHcloud no longer has this system at this place. Choose another one.", "OVHcloud'da bu yerde bu sistem artık yok. Başka birini seçin."))
	}
	net, err := o.network(ctx, w.Place)
	if err != nil {
		return machine{}, err
	}
	k, err := o.sshKey(ctx, w)
	if err != nil {
		return machine{}, err
	}
	var s ovhServer
	err = o.do(ctx, "POST", o.project+"/instance", nil, map[string]any{
		"name": w.Name + "-" + w.Mark, "region": w.Place, "flavorId": flavors[n].ID, "imageId": image, "sshKeyId": k,
		"networks": []map[string]string{{"networkId": net}}, "userData": w.Script, "monthlyBilling": false,
	}, &s)
	if err != nil {
		return machine{}, err
	}
	return s.machine(), nil
}

// network returns the ID of the public network at a place. A server that does not ask for it has no public address. Next
// to it some places have "Ext-Net-Baremetal", which is for other machines.
func (o ovhAPI) network(ctx context.Context, place string) (string, error) {
	var all []struct {
		ID, Name string
		Regions  []struct{ Region string }
	}
	if err := o.do(ctx, "GET", o.project+"/network/public", nil, nil, &all); err != nil {
		return "", err
	}
	for _, n := range all {
		for _, r := range n.Regions {
			if n.Name == "Ext-Net" && r.Region == place {
				return n.ID, nil
			}
		}
	}
	return "", core.Conflict("no_public_network", core.T("OVHcloud has no public network at this place. Choose another place.", "OVHcloud'un bu yerde herkese açık ağı yok. Başka bir yer seçin."))
}

// sshKey returns the ID of the key at a place. All servers share it, and it stays there: it costs nothing.
func (o ovhAPI) sshKey(ctx context.Context, w wish) (string, error) {
	type sshKey struct{ ID, PublicKey string }
	var all []sshKey
	if err := o.do(ctx, "GET", o.project+"/sshkey", url.Values{"region": {w.Place}}, nil, &all); err != nil {
		return "", err
	}
	want := strings.Fields(w.Key)
	for _, k := range all {
		if has := strings.Fields(k.PublicKey); len(has) > 1 && len(want) > 1 && slices.Equal(has[:2], want[:2]) {
			return k.ID, nil
		}
	}
	var k sshKey
	err := o.do(ctx, "POST", o.project+"/sshkey", nil, map[string]string{"name": w.Mark, "publicKey": w.Key, "region": w.Place}, &k)
	return k.ID, err
}

func (o ovhAPI) find(ctx context.Context, mark string) (out []machine, err error) {
	var all []ovhServer // of all regions, the API knows no pages here
	err = o.do(ctx, "GET", o.project+"/instance", nil, nil, &all)
	for _, s := range all {
		if strings.HasSuffix(s.Name, "-"+mark) && s.Status != "DELETED" {
			out = append(out, s.machine())
		}
	}
	return out, err
}

func (o ovhAPI) server(ctx context.Context, id string) (s ovhServer, err error) {
	err = o.do(ctx, "GET", o.project+"/instance/"+url.PathEscape(id), nil, nil, &s)
	if refused(err).Status == http.StatusNotFound || err == nil && s.Status == "DELETED" {
		err = errGone
	}
	return s, err
}

func (o ovhAPI) look(ctx context.Context, id string) (machine, error) {
	s, err := o.server(ctx, id)
	if err != nil {
		return machine{}, err
	}
	if s.Status == "ERROR" { // so it ends too when the place turns out to be full
		return machine{}, core.Conflict("server_failed", core.T("OVHcloud could not start this server. Delete it here, then choose another size or another place.", "OVHcloud bu sunucuyu başlatamadı. Buradan silin, sonra başka bir boyut ya da yer seçin."))
	}
	return s.machine(), nil
}

type ovhVolume struct {
	ID, Region, Description string
	AttachedTo              []string
}

// remove deletes the server and then what the company leaves behind: volumes, their backups and snapshots, and the
// images of the server itself. Its disk and its own address go with it. Without the server nobody could tell any more
// whose a volume was, so each gets a description before, and a second try finds it after an interruption.
func (o ovhAPI) remove(ctx context.Context, id string) error {
	if id == "" {
		return errors.New("rent: remove without a server") // the list of snapshots would be that of everybody
	}
	s, err := o.server(ctx, id)
	if err == nil {
		err = o.removeServer(ctx, s)
	}
	if err != nil && err != errGone {
		return err
	}
	var mine []ovhVolume
	if err := until(ctx, func() (bool, error) {
		mine, err = o.volumes(ctx, func(v ovhVolume) bool {
			return v.Description == ovhOwner+id && (len(v.AttachedTo) == 0 || slices.Equal(v.AttachedTo, []string{id}))
		})
		return !slices.ContainsFunc(mine, func(v ovhVolume) bool { return len(v.AttachedTo) > 0 }), err
	}); err != nil {
		return err
	}
	for _, v := range mine {
		of := func(t ovhThing) bool { return t.VolumeID == v.ID }
		for _, list := range []string{"/region/" + url.PathEscape(v.Region) + "/volumeBackup", "/volume/snapshot"} {
			if err := o.clear(ctx, list, nil, of); err != nil {
				return err
			}
		}
		if err := o.clear(ctx, "/volume", nil, func(t ovhThing) bool { return t.ID == v.ID }); err != nil {
			return err
		}
	}
	return o.clearSnapshots(ctx, id)
}

// clearSnapshots goes by what the company answers when it is asked for those of one server, because the snapshots
// themselves do not say whose they are. So it first asks for those of a server that cannot exist: were there any, the
// answer would hold what belongs to others.
func (o ovhAPI) clearSnapshots(ctx context.Context, id string) error {
	var nobodys []ovhThing
	if err := o.do(ctx, "GET", o.project+"/snapshot", url.Values{"instanceId": {ovhNobody}}, nil, &nobodys); err != nil {
		return err
	}
	if len(nobodys) > 0 {
		return core.Conflict("whose_snapshots", core.T("The server is deleted, but OVHcloud does not say which snapshots were made of it. Look there under “Instance Snapshot” and delete those you no longer need, because they cost money.",
			"Sunucu silindi ama OVHcloud hangi anlık görüntülerin (snapshot) ondan alındığını söylemiyor. Orada “Instance Snapshot” bölümüne bakın ve artık gerekmeyenleri silin, çünkü ücretlidirler."))
	}
	return o.clear(ctx, "/snapshot", url.Values{"instanceId": {id}}, func(ovhThing) bool { return true })
}

func (o ovhAPI) removeServer(ctx context.Context, s ovhServer) error {
	id := url.PathEscape(s.ID)
	volumes, err := o.volumes(ctx, func(v ovhVolume) bool { return slices.Equal(v.AttachedTo, []string{s.ID}) })
	if err != nil {
		return err
	}
	for _, v := range volumes {
		if err := o.do(ctx, "PUT", o.project+"/volume/"+url.PathEscape(v.ID), nil, map[string]string{"description": ovhOwner + s.ID}, nil); err != nil {
			return err
		}
	}
	region := "/region/" + url.PathEscape(s.Region)
	if err := o.clear(ctx, region+"/workflow/backup", nil, func(t ovhThing) bool { return t.InstanceID == s.ID }); err != nil {
		return err
	}
	var ports []struct{ ID string }
	if err := o.do(ctx, "GET", o.project+"/instance/"+id+"/interface", nil, nil, &ports); err != nil {
		return err
	}
	if err := o.clear(ctx, region+"/floatingip", nil, func(t ovhThing) bool {
		return slices.ContainsFunc(ports, func(p struct{ ID string }) bool { return p.ID != "" && p.ID == t.AssociatedEntity.ID })
	}); err != nil {
		return err
	}
	if s.Status != "DELETING" {
		if err := o.do(ctx, "DELETE", o.project+"/instance/"+id, nil, nil, nil); err != nil && refused(err).Status != http.StatusNotFound {
			return err
		}
	}
	return until(ctx, func() (bool, error) {
		_, err := o.server(ctx, s.ID)
		return false, err // errGone in the end
	})
}

func (o ovhAPI) volumes(ctx context.Context, which func(ovhVolume) bool) (all []ovhVolume, err error) {
	err = o.do(ctx, "GET", o.project+"/volume", nil, nil, &all)
	return slices.DeleteFunc(all, func(v ovhVolume) bool { return !which(v) }), err
}

// ovhThing is anything that costs money and belongs to a server or a volume.
type ovhThing struct {
	ID, InstanceID, VolumeID, Status string
	AssociatedEntity                 struct{ ID string }
}

// clear deletes what a list holds of a server, and waits until the list no longer has it.
func (o ovhAPI) clear(ctx context.Context, list string, q url.Values, mine func(ovhThing) bool) error {
	asked := map[string]bool{}
	return until(ctx, func() (bool, error) {
		var all []ovhThing
		// Not every region has all of these, and where the company has no such list there is nothing in it. The question
		// itself is always the same, so a refusal of it speaks of the region. The lists of the whole project always exist.
		err := o.do(ctx, "GET", o.project+list, q, nil, &all)
		missing := strings.HasPrefix(list, "/region/") && slices.Contains([]int{http.StatusNotFound, http.StatusBadRequest, http.StatusNotImplemented}, refused(err).Status)
		if err != nil && !missing {
			return false, err
		}
		done := true
		for _, t := range all {
			if !mine(t) {
				continue
			}
			done = false
			if asked[t.ID] || strings.EqualFold(t.Status, "deleting") {
				continue
			}
			if err := o.do(ctx, "DELETE", o.project+list+"/"+url.PathEscape(t.ID), nil, nil, nil); err != nil && refused(err).Status != http.StatusNotFound {
				return false, err
			}
			asked[t.ID] = true
		}
		return done, nil
	})
}
