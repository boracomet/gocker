package rent

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/lazyre"
)

// ionos is built from https://api.ionos.com/docs/cloud/v6 (Cloud API) and https://api.ionos.com/docs/billing/v3 (prices).
//
// Of the servers there we offer the Cubes: their price is one number that holds the disk. A server lives in a data
// center, which costs nothing. So every server gets one of its own, and with it goes everything that was made for it.
var ionos = &kind{
	ID: "ionos", Name: "IONOS Cloud",
	Fields: []Field{{ID: "token", Label: core.T("Token value", "Token değeri (Token Value)"), Secret: true,
		Help: core.T("IONOS shows it once, right after you made it. It is the long text, not the Token ID.", "IONOS bunu yalnızca bir kez, oluşturduğunuz anda gösterir. Token ID değil, uzun olan metindir.")}},
	Make: "https://dcd.ionos.com/",
	Steps: []core.Text{
		core.T("Sign in to the Data Center Designer (DCD) as the owner or an administrator of the contract. IONOS shows the prices to nobody else. The token can do everything this user can do, so keep it only here.",
			"Data Center Designer'da (DCD) sözleşmenin sahibi ya da bir yöneticisi olarak oturum açın. IONOS fiyatları başka kimseye göstermez. Token bu kullanıcının yapabildiği her şeyi yapabilir, bu yüzden onu yalnızca burada saklayın."),
		core.T("Open “Menu”, then “Management”, then “Token Manager”.", "“Menu”, ardından “Management”, sonra “Token Manager” bölümünü açın."),
		core.T("Choose under “TTL” how long the token is valid, at most 365 days, and click “Generate Token”.",
			"“TTL” altında token'ın ne kadar süre geçerli olacağını seçin (en fazla 365 gün) ve “Generate Token” düğmesine tıklayın."),
		core.T("Copy the “Token Value” right away and paste it here.", "“Token Value” değerini hemen kopyalayıp buraya yapıştırın."),
	},
	Note: core.T("IONOS bills by the hour; the price of a month is that of 730 hours, with the disk and the address. A suspended server costs the same. Outgoing traffic beyond the free amount in the price list of IONOS costs extra. The address stays as long as you do not suspend the server or remove its network card there. Every server gets a data center of its own at IONOS, which is deleted together with the server. So put no other servers or disks into it: as long as there are any, Gocker deletes nothing and tells you what to do. Snapshots and reserved IP blocks that you made there yourself stay and go on costing money. A token ends after a year at the latest: put a new one here before that.",
		"IONOS saatlik ücret alır; aylık fiyat, disk ve adres dahil 730 saatin fiyatıdır. Askıya alınan (suspend) sunucu da aynı ücrete tabidir. IONOS fiyat listesindeki ücretsiz miktarı aşan giden trafik ayrıca ücretlidir. Orada sunucuyu askıya almadığınız ve ağ kartını kaldırmadığınız sürece adres aynı kalır. IONOS'ta her sunucu için ayrı bir veri merkezi (data center) açılır ve sunucuyla birlikte silinir. Bu yüzden içine başka sunucu ya da disk koymayın: bunlardan biri olduğu sürece Gocker hiçbir şeyi silmez ve ne yapmanız gerektiğini söyler. Orada kendiniz oluşturduğunuz anlık görüntüler (snapshot) ve ayrılmış IP blokları kalır ve ücretlendirilmeye devam eder. Token en geç bir yıl sonra sona erer: ondan önce buraya yenisini girin."),
	Net:  true,
	Base: "https://api.ionos.com",
	open: func(k key, base string, c *http.Client) (company, error) {
		return ionosAPI{&wire{name: "IONOS", base: base, http: c, sign: bearer(strings.TrimSpace(k["token"])), words: ionosWords, means: ionosMeans}}, nil
	},
}

const (
	ionosCloud = "/cloudapi/v6"
	ionosPage  = 1000 // data centers in one answer
)

// ionosCities are the places where the service catalog of IONOS says that there are Cubes. The API does not tell.
// https://docs.ionos.com/cloud/support/general-information/service-catalog
var ionosCities = map[string]string{
	"de/fra": "Frankfurt", "de/txl": "Berlin", "es/vit": "Logroño", "fr/par": "Paris",
	"gb/bhx": "Worcester", "gb/lhr": "London", "us/ewr": "Newark", "us/mci": "Lenexa",
}

type ionosAPI struct{ *wire }

type ionosItem[T any] struct {
	ID       string
	Metadata struct {
		State       string // BUSY as long as a change is under way
		CreatedDate string
	}
	Properties T
}

type ionosList[T any] struct {
	Items []ionosItem[T]
	Links struct{ Next string } `json:"_links"`
}

type ionosContract struct {
	ContractNumber int64
	ResourceLimits struct {
		DynamicIpsLimitTotal  *int64 // nil = no limit
		DynamicIpsProvisioned int64
	}
}

type ionosImage struct {
	Name, Location, ImageType, LicenceType, CloudInit string
	Public                                            bool
	ImageAliases, RequiredFeatures                    []string
}

type ionosCenter struct{ Name, Description, Location string }

// ionosWhole is a data center with what is in it.
type ionosWhole struct {
	ionosItem[ionosCenter]
	Entities struct {
		Lans    ionosList[struct{ Public bool }]
		Servers struct{ Items []ionosServer }

		Volumes, LoadBalancers, NetworkLoadBalancers, NatGateways ionosList[struct{}]
	}
}

// split tells our server, whose disk is named after the mark, from what others put into its data center. A second disk on
// our server is theirs too.
func (d ionosWhole) split(mark string) (ours *ionosServer, others bool) {
	e, disks := d.Entities, 0
	marked := func(v ionosItem[struct{ Name string }]) bool { return v.Properties.Name == mark }
	for i, s := range e.Servers.Items {
		if has := s.Entities.Volumes.Items; slices.ContainsFunc(has, marked) {
			ours, disks, others = &e.Servers.Items[i], 1, others || len(has) > 1
		} else {
			others = true
		}
	}
	return ours, others || len(e.Volumes.Items) > disks || len(e.LoadBalancers.Items)+len(e.NetworkLoadBalancers.Items)+len(e.NatGateways.Items) > 0
}

// ionosID is the ID of a server here. The contract is in it because IONOS says "not found" to the token of another
// contract too, and the mark because the data center alone does not tell which server in it is ours.
func ionosID(contract int64, center, mark string) string {
	return strconv.FormatInt(contract, 10) + "/" + center + "/" + mark
}

func ionosParts(id string) (contract, center, mark string) {
	contract, rest, _ := strings.Cut(id, "/")
	center, mark, _ = strings.Cut(rest, "/")
	return contract, center, mark
}

type ionosServer struct {
	ionosItem[struct{ Name, VmState string }]
	Entities struct {
		Nics    ionosList[struct{ Ips []string }]
		Volumes ionosList[struct{ Name string }]
	}
}

func ionosWords(_ int, body []byte) (code, said string) {
	var a struct {
		Messages []struct{ ErrorCode, Message string }
	}
	_ = json.Unmarshal(body, &a) // what is no JSON has no words
	for _, m := range a.Messages {
		if code == "" {
			code = m.ErrorCode
		}
		said += m.Message + " "
	}
	return code, said
}

// ionosMeans goes by the words, because IONOS publishes no list of its error codes. Its documentation shows "your
// personal limit of 10 dynamic public IPs would be exhausted".
func ionosMeans(status int, _, said string) *core.Error {
	said = strings.ToLower(said)
	if status < 500 && status != http.StatusTooManyRequests && strings.Contains(said, "limit") && (strings.Contains(said, "exhaust") || strings.Contains(said, "exceed")) {
		return errLimit("IONOS")
	}
	return nil
}

func ionosDepth(n string) url.Values { return url.Values{"depth": {n}} }

func (c ionosAPI) contract(ctx context.Context) (ionosContract, error) {
	var l ionosList[ionosContract]
	if err := c.do(ctx, "GET", ionosCloud+"/contracts", ionosDepth("1"), nil, &l); err != nil {
		return ionosContract{}, err
	}
	if len(l.Items) != 1 || l.Items[0].Properties.ContractNumber == 0 {
		return ionosContract{}, core.Conflict("company_contract", core.T("This token does not belong to exactly one contract at IONOS. Make one with a user who has a single contract.",
			"Bu token IONOS'ta tam olarak bir sözleşmeye ait değil. Tek sözleşmesi olan bir kullanıcıyla yeni bir tane oluşturun."))
	}
	return l.Items[0].Properties, nil
}

type ionosProduct struct {
	MeterID, MeterDesc, Unit, Type string
	Deprecated                     bool
	UnitCost                       *struct{ Quantity, Unit string }
}

func (c ionosAPI) products(ctx context.Context, contract string) ([]ionosProduct, error) {
	var a struct{ Products []ionosProduct }
	err := c.do(ctx, "GET", "/billing/"+url.PathEscape(contract)+"/products", nil, nil, &a)
	return a.Products, err
}

func (c ionosAPI) prices(ctx context.Context) ([]ionosProduct, error) {
	contract, err := c.contract(ctx)
	if err != nil {
		return nil, err
	}
	return c.products(ctx, strconv.FormatInt(contract.ContractNumber, 10))
}

// check reads the prices, which only those may do who may also open servers: the owner and the administrators.
func (c ionosAPI) check(ctx context.Context) error {
	_, err := c.prices(ctx)
	return err
}

var ionosNoWord = lazyre.New(`[^a-z0-9]+`)

func ionosWordsOf(s string) []string {
	return strings.Fields(strings.ReplaceAll(ionosNoWord.ReplaceAllString(strings.ToLower(s), " ")+" ", "cubes ", "cube "))
}

// ionosPrice finds what an hour of a Cube costs: the description of the product holds every word of its name. When two
// products fit, the dearer one counts, so that nobody pays more than they saw.
func ionosPrice(products []ionosProduct, name string) (hour *big.Rat, currency string) {
	for _, p := range products {
		said := ionosWordsOf(p.MeterDesc)
		if !strings.HasPrefix(p.MeterID, "CUBE") || p.Deprecated || p.Type == "commitment" || p.Unit != "1hour" || p.UnitCost == nil ||
			slices.ContainsFunc(ionosWordsOf(name), func(w string) bool { return !slices.Contains(said, w) }) {
			continue
		}
		if n, ok := new(big.Rat).SetString(p.UnitCost.Quantity); ok && n.Sign() > 0 && (hour == nil || n.Cmp(hour) > 0) {
			hour, currency = n, p.UnitCost.Unit
		}
	}
	return hour, currency
}

func (c ionosAPI) offers(ctx context.Context) (Offers, error) {
	var o Offers
	products, err := c.prices(ctx)
	if err != nil {
		return o, err
	}
	images, err := c.images(ctx)
	if err != nil {
		return o, err
	}
	var places ionosList[struct{}]
	if err := c.do(ctx, "GET", ionosCloud+"/locations", ionosDepth("1"), nil, &places); err != nil {
		return o, err
	}
	for _, p := range places.Items {
		city := ionosCities[ionosMetro(p.ID)]
		if city == "" || !slices.ContainsFunc(images, func(i ionosSystem) bool { return i.at(p.ID) }) {
			continue
		}
		o.Places = append(o.Places, Place{ID: p.ID, Name: city + strings.ReplaceAll(strings.TrimPrefix(p.ID, ionosMetro(p.ID)), "/", " "), Country: strings.ToUpper(p.ID[:2])})
	}
	var templates ionosList[struct {
		Name                    string
		Cores, RAM, StorageSize float64
		Gpus                    []json.RawMessage
	}]
	if err := c.do(ctx, "GET", ionosCloud+"/templates", ionosDepth("1"), nil, &templates); err != nil {
		return o, err
	}
	for _, t := range templates.Items {
		p := t.Properties
		// What is only called "Cubes" cannot be ordered any more since October 2024, says the service catalog.
		if len(p.Gpus) > 0 || strings.HasPrefix(strings.ToLower(p.Name), "cubes ") {
			continue
		}
		hour, currency := ionosPrice(products, p.Name)
		if hour == nil || o.Currency != "" && o.Currency != currency {
			continue
		}
		o.Currency = currency
		price := Price{Month: new(big.Rat).Mul(hour, big.NewRat(730, 1)).FloatString(2), Hour: strings.TrimRight(strings.TrimRight(hour.FloatString(6), "0"), ".")}
		s := Size{ID: t.ID, Name: p.Name, Cores: int(p.Cores), Memory: int64(p.RAM * (1 << 20)), Disk: int64(p.StorageSize * gb), Arch: "amd64", Prices: map[string]Price{}}
		for _, at := range o.Places {
			s.Prices[at.ID] = price
		}
		o.Sizes = append(o.Sizes, s)
	}
	if len(o.Sizes) == 0 {
		return o, core.Conflict("no_prices", core.T("IONOS shows no prices for its Cubes in this account, so no server can be opened from here.",
			"IONOS bu hesapta Cube sunucuları için fiyat göstermiyor, bu yüzden buradan sunucu açılamaz."))
	}
	for _, i := range images {
		o.Systems = append(o.Systems, System{ID: i.system, Name: systemName(i.system)})
	}
	return o, nil
}

// ionosMetro is the city of a location: "de/fra" for "de/fra/2".
func ionosMetro(location string) string {
	country, rest, _ := strings.Cut(location, "/")
	city, _, _ := strings.Cut(rest, "/")
	return country + "/" + city
}

type ionosSystem struct{ id, system, location, made string }

func (i ionosSystem) at(place string) bool {
	return i.location == place || i.location == ionosMetro(place)
}

var ionosSystemName = lazyre.New(`(?i)^(ubuntu|debian)[-: ](\d+(?:\.\d+)*)(?:[-_ ]|$)`)

// images lists what a server can start with and that runs our script, the newest first.
func (c ionosAPI) images(ctx context.Context) ([]ionosSystem, error) {
	var l ionosList[ionosImage]
	if err := c.do(ctx, "GET", ionosCloud+"/images", ionosDepth("1"), nil, &l); err != nil {
		return nil, err
	}
	var out []ionosSystem
	for _, i := range l.Items {
		p := i.Properties
		if !p.Public || p.ImageType != "HDD" || p.LicenceType != "LINUX" || p.CloudInit != "V1" || len(p.RequiredFeatures) > 0 {
			continue
		}
		for _, name := range append(p.ImageAliases, p.Name) {
			if m := ionosSystemName.FindStringSubmatch(name); m != nil && systemID(m[1], m[2]) != "" {
				out = append(out, ionosSystem{i.ID, systemID(m[1], m[2]), p.Location, i.Metadata.CreatedDate})
				break
			}
		}
	}
	slices.SortStableFunc(out, func(a, b ionosSystem) int { return strings.Compare(b.made, a.made) })
	return out, nil
}

func (c ionosAPI) image(ctx context.Context, system, place string) (string, error) {
	images, err := c.images(ctx)
	if err != nil {
		return "", err
	}
	for _, location := range []string{place, ionosMetro(place)} {
		for _, i := range images {
			if i.system == system && i.location == location {
				return i.id, nil
			}
		}
	}
	return "", core.Conflict("no_system", core.Tf("IONOS does not have %s at this place. Choose another system or another place.", "IONOS bu yerde %s sunmuyor. Başka bir sistem ya da yer seçin.", systemName(system)))
}

type ionosBody map[string]any

func ionosItems(properties, entities ionosBody) ionosBody {
	item := ionosBody{"properties": properties}
	if entities != nil {
		item["entities"] = entities
	}
	return ionosBody{"items": []ionosBody{item}}
}

func (c ionosAPI) create(ctx context.Context, w wish) (machine, error) {
	image, err := c.image(ctx, w.System, w.Place)
	if err != nil {
		return machine{}, err
	}
	contract, err := c.contract(ctx)
	if err != nil {
		return machine{}, err
	}
	// IONOS accepts a server for which no address is left, and only then fails.
	if l := contract.ResourceLimits; l.DynamicIpsLimitTotal != nil && l.DynamicIpsProvisioned >= *l.DynamicIpsLimitTotal {
		return machine{}, errLimit("IONOS")
	}
	id, lan, err := c.center(ctx, w)
	if err != nil {
		return machine{}, c.undo(ctx, w.Mark, err)
	}
	// Nothing closes a port as long as the firewall of the network card is off.
	err = c.do(ctx, "POST", ionosCenterPath(id)+"/servers", nil, ionosBody{
		"properties": ionosBody{"name": w.Name, "hostname": w.Name, "type": "CUBE", "templateUuid": w.Size},
		"entities": ionosBody{
			"volumes": ionosItems(ionosBody{"name": w.Mark, "type": "DAS", "image": image, "sshKeys": []string{w.Key}, "userData": base64.StdEncoding.EncodeToString([]byte(w.Script))}, nil),
			"nics":    ionosItems(ionosBody{"name": w.Name, "lan": lan, "dhcp": true, "firewallActive": false}, nil),
		},
	}, nil)
	if s := refused(err).Status; s >= 400 && s < 500 {
		return machine{}, c.undo(ctx, w.Mark, err)
	}
	if err != nil {
		return machine{}, err
	}
	return machine{ID: ionosID(contract.ContractNumber, id, w.Mark)}, nil
}

func ionosCenterPath(id string) string { return ionosCloud + "/datacenters/" + url.PathEscape(id) }

// center makes the data center with its way to the internet and waits until a server can stand in it. The mark is its
// description from the first moment; a label would be a second request.
func (c ionosAPI) center(ctx context.Context, w wish) (id string, lan int, err error) {
	var made ionosItem[struct{}]
	err = c.do(ctx, "POST", ionosCloud+"/datacenters", nil, ionosBody{
		"properties": ionosBody{"name": w.Name, "description": w.Mark, "location": w.Place},
		"entities":   ionosBody{"lans": ionosItems(ionosBody{"name": w.Name, "public": true}, nil)},
	}, &made)
	if err == nil && made.ID == "" {
		err = errAway("IONOS")
	}
	if err != nil {
		return "", 0, err
	}
	err = until(ctx, func() (bool, error) {
		d, err := c.get(ctx, made.ID)
		if err == errGone { // it is new
			return false, nil
		}
		if err != nil || d.Metadata.State != "AVAILABLE" {
			return false, err
		}
		for _, l := range d.Entities.Lans.Items {
			if l.Properties.Public {
				lan, err = strconv.Atoi(l.ID)
				return err == nil, err
			}
		}
		return false, errRefused("IONOS", "")
	})
	return made.ID, lan, err
}

// undo takes away the empty data center when no server came into it, and passes on why. What it cannot delete costs
// nothing and is found by its mark.
func (c ionosAPI) undo(ctx context.Context, mark string, why error) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
	defer cancel()
	found, _ := c.find(ctx, mark)
	for _, m := range found {
		_, center, _ := ionosParts(m.ID)
		if d, err := c.get(ctx, center); err == nil && len(d.Entities.Servers.Items) == 0 {
			_ = c.remove(ctx, m.ID)
		}
	}
	return why
}

func (c ionosAPI) find(ctx context.Context, mark string) ([]machine, error) {
	contract, err := c.contract(ctx)
	if err != nil {
		return nil, err
	}
	var out []machine
	for offset := 0; ; {
		var l ionosList[ionosCenter]
		q := url.Values{"depth": {"1"}, "limit": {strconv.Itoa(ionosPage)}, "offset": {strconv.Itoa(offset)}}
		if err := c.do(ctx, "GET", ionosCloud+"/datacenters", q, nil, &l); err != nil {
			return nil, err
		}
		for _, d := range l.Items {
			if d.Properties.Location == "" { // every data center has one: this answer does not show what we look for
				return nil, errAway("IONOS")
			}
			if d.Properties.Description == mark {
				out = append(out, machine{ID: ionosID(contract.ContractNumber, d.ID, mark)})
			}
		}
		offset += len(l.Items)
		if len(l.Items) == 0 || l.Links.Next == "" && len(l.Items) < ionosPage {
			return out, nil
		}
	}
}

func (c ionosAPI) get(ctx context.Context, center string) (d ionosWhole, err error) {
	err = c.do(ctx, "GET", ionosCenterPath(center), ionosDepth("5"), nil, &d)
	if refused(err).Status == http.StatusNotFound {
		err = errGone
	}
	return d, err
}

// whole believes "not found" only when the token still belongs to an administrator of the contract: from everybody
// else IONOS may hide a server that goes on costing money.
func (c ionosAPI) whole(ctx context.Context, contract, center string) (ionosWhole, error) {
	d, err := c.get(ctx, center)
	if err == errGone {
		if _, e := c.products(ctx, contract); e != nil {
			err = e
		}
	}
	return d, err
}

func (c ionosAPI) look(ctx context.Context, id string) (machine, error) {
	contract, center, mark := ionosParts(id)
	d, err := c.whole(ctx, contract, center)
	if err != nil {
		return machine{}, err
	}
	m := machine{ID: id}
	ours, _ := d.split(mark)
	if ours != nil {
		m.Running = ours.Properties.VmState == "RUNNING" && ours.Metadata.State == "AVAILABLE"
		for _, n := range ours.Entities.Nics.Items {
			for _, ip := range n.Properties.Ips {
				if a, err := netip.ParseAddr(ip); err == nil && a.Is4() && !a.IsPrivate() && m.Address == "" {
					m.Address = ip
				}
			}
		}
	}
	if m.Address != "" || d.Metadata.State != "AVAILABLE" {
		return m, nil
	}
	status, said, err := c.outcome(ctx, "POST", center+"/servers")
	switch {
	case err != nil:
		return machine{}, err
	case status == "FAILED":
		if e := ionosMeans(0, "", said); e != nil {
			return machine{}, e
		}
		return machine{}, errRefused("IONOS", said)
	case ours == nil && !ionosWaits(status): // its empty data center costs nothing, and remove takes it away
		return machine{}, errGone
	}
	return m, nil
}

func ionosWaits(status string) bool { return status == "QUEUED" || status == "RUNNING" }

// outcome tells what became of the newest request to an address: IONOS accepts first, works later, and then may fail.
// The status is "" when there was no such request.
func (c ionosAPI) outcome(ctx context.Context, method, end string) (status, said string, err error) {
	var l ionosList[struct{ Method, URL string }]
	q := url.Values{"depth": {"1"}, "filter.method": {method}, "filter.url": {end}}
	if err := c.do(ctx, "GET", ionosCloud+"/requests", q, nil, &l); err != nil {
		return "", "", err
	}
	var id, made string
	for _, r := range l.Items {
		if r.Properties.Method == method && strings.HasSuffix(r.Properties.URL, end) && r.Metadata.CreatedDate >= made {
			id, made = r.ID, r.Metadata.CreatedDate
		}
	}
	if id == "" {
		return "", "", nil
	}
	var a struct {
		Metadata struct{ Status, Message string }
	}
	err = c.do(ctx, "GET", ionosCloud+"/requests/"+url.PathEscape(id)+"/status", nil, nil, &a)
	return a.Metadata.Status, a.Metadata.Message, err
}

func (c ionosAPI) remove(ctx context.Context, id string) error {
	contract, center, mark := ionosParts(id)
	d, err := c.whole(ctx, contract, center)
	if err == errGone {
		return nil
	}
	if err != nil {
		return err
	}
	if _, others := d.split(mark); others {
		return core.Conflict("company_shared", core.Tf("Other servers, disks or load balancers are in the data center “%s” at IONOS, and they would be deleted too, so nothing was deleted. Take a snapshot there of the disks you want to keep, delete what does not belong to this server and try again.",
			"IONOS'taki “%s” veri merkezinde başka sunucular, diskler ya da yük dengeleyiciler var ve onlar da silinirdi, bu yüzden hiçbir şey silinmedi. Saklamak istediğiniz disklerin orada anlık görüntüsünü (snapshot) alın, bu sunucuya ait olmayanları silin ve yeniden deneyin.", d.Properties.Name))
	}
	status := ""
	if d.Metadata.State != "AVAILABLE" { // perhaps it is being deleted since an earlier try
		if status, _, err = c.outcome(ctx, "DELETE", center); err != nil {
			return err
		}
	}
	if !ionosWaits(status) {
		if err := c.do(ctx, "DELETE", ionosCenterPath(center), nil, nil, nil); err != nil && refused(err).Status != http.StatusNotFound {
			return err
		}
	}
	idle := 0
	return until(ctx, func() (bool, error) {
		d, err := c.whole(ctx, contract, center)
		if err == errGone {
			return true, nil
		}
		if err == nil && d.Metadata.State == "AVAILABLE" {
			idle++
		}
		if err != nil || idle < 5 {
			return false, err
		}
		// Nothing works on it any more, and it is still there.
		status, said, err := c.outcome(ctx, "DELETE", center)
		if err != nil || ionosWaits(status) {
			return false, err
		}
		return false, errRefused("IONOS", said)
	})
}
