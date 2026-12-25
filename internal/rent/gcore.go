package rent

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

// These steps belong to every key.
var (
	gcoreStepOpen  = core.T("Sign in to the Gcore Customer Portal.", "Gcore Customer Portal'da oturum açın.")
	gcoreStepToken = core.T("Click your picture at the top right, then “Profile”, then “API tokens”, then “Create token”. Give it a name, and choose “Never expire” or a date on which you will make a new one.", "Sağ üstteki resminize, ardından “Profile”, “API tokens” ve “Create token” düğmelerine tıklayın. Bir ad verin; “Never expire” seçeneğini ya da yeni bir tane oluşturacağınız tarihi seçin.")
	gcoreStepRest  = core.T("Give the other products as few rights as the page allows.", "Diğer ürünlere sayfanın izin verdiği en az yetkiyi verin.")
	gcoreStepCopy  = core.T("Click “Create” and copy the token.", "“Create” düğmesine tıklayın ve anahtarı kopyalayın.")
)

var gcoreKind = &kind{
	ID: "gcore", Name: "Gcore",
	Base: "https://api.gcore.com",
	Make: "https://portal.gcore.com",
	Fields: []Field{
		{ID: "token", Label: core.T("API token", "API anahtarı (API token)"), Secret: true,
			Help: core.T("Gcore shows it once, when it is made.", "Gcore bunu yalnızca oluşturulurken bir kez gösterir.")},
		{ID: "project", Label: core.T("Project ID", "Proje kimliği (Project ID)"), Example: "123456", Only: forServers,
			Help: core.T("A number. The servers are opened in this project. The list of projects in Gcore Cloud shows it beside the name.", "Bir sayıdır. Sunucular bu projede açılır. Gcore Cloud'daki proje listesinde proje adının yanında görünür.")},
	},
	Steps: []core.Text{gcoreStepOpen,
		core.T("If you have not used Gcore Cloud yet, open “Cloud” in the menu and activate it.", "Gcore Cloud'u henüz kullanmadıysanız menüden “Cloud” bölümünü açıp etkinleştirin."),
		gcoreStepToken,
		core.T("As the role for Cloud, choose “Project User” for your project. It may open and delete servers there, but not manage people.", "Cloud için rol olarak projenizde “Project User” seçin. Bu rol orada sunucu açıp silebilir, ama kullanıcıları yönetemez."),
		gcoreStepRest, gcoreStepCopy},
	Note: core.T("The price holds the server, its disk, its public IPv4 address and the tax Gcore adds for you. Traffic of these servers costs nothing extra. Gcore bills by the minute, and the disk and the address also cost money while the server is switched off. A disk or an address that you attach there yourself stays when the server is deleted, and goes on costing money. When you activate Gcore Cloud, it charges 4 euros in advance, which count towards your use and are not paid back.", "Fiyat; sunucuyu, diskini, genel IPv4 adresini ve Gcore'un size eklediği vergiyi içerir. Bu sunucuların trafiği için ek ücret alınmaz. Gcore dakikalık ücret alır; disk ve adres, sunucu kapalıyken de ücretlidir. Orada kendiniz bağladığınız disk ya da adres, sunucu silindiğinde kalır ve ücretlendirilmeye devam eder. Gcore Cloud'u etkinleştirdiğinizde önceden 4 euro alınır; bu tutar kullanımınızdan düşülür ve geri ödenmez."),
	open: func(k key, base string, c *http.Client) (company, error) {
		token, project := strings.TrimSpace(k["token"]), strings.TrimSpace(k["project"])
		if _, err := strconv.ParseUint(project, 10, 63); err != nil {
			return nil, core.Bad("project", "bad_project", core.T("The project ID is a number, such as 123456.", "Proje kimliği 123456 gibi bir sayıdır."))
		}
		return &gcore{project: project, wire: wire{name: "Gcore", base: base, http: c, words: gcoreWords, means: gcoreMeans,
			sign: func(r *http.Request, _ []byte) error { r.Header.Set("Authorization", "APIKey "+token); return nil }}}, nil
	},

	names: gcoreNames,
	NSteps: []core.Text{gcoreStepOpen, gcoreStepToken,
		core.T("As the role for Managed DNS, choose one that may change records.", "Managed DNS için kayıtları değiştirebilen bir rol seçin."),
		gcoreStepRest, gcoreStepCopy},
}

// gcore gives everything it makes for one order the same mark, because disk and address outlive a server there. The ID
// of a machine is "region/mark" and leads to all of it, also when there is no server any more or not yet.
type gcore struct {
	wire
	project string
}

// gcoreSorts are the two kinds of virtual machines, as they stand in the paths. A basic VM shares its cores and has a
// disk of its own; an instance starts from a volume that is made before.
var gcoreSorts = []string{"basic_vms", "instances"}

const gcoreTag = "gocker" // the name of the tag that holds the mark

// gcoreDisks are the sizes a volume can have, in GiB. The company leaves the choice to us, and one question tells the
// prices of all of them.
var gcoreDisks = []int64{25, 50, 100}

func gcoreWords(_ int, body []byte) (code, said string) {
	var no struct {
		Type, Detail string
		Context      struct{ Reason string }
		Errors       []struct{ Detail string }
	}
	_ = json.Unmarshal(body, &no)
	if no.Context.Reason != "" {
		no.Type += ":" + no.Context.Reason
	}
	for _, e := range no.Errors {
		no.Detail += " " + e.Detail
	}
	return no.Type, no.Detail
}

func gcoreMeans(_ int, code, _ string) *core.Error {
	switch code {
	case "quota-exceeded":
		return errLimit("Gcore")
	case "not-available:capacity":
		return errSoldOut("Gcore")
	case "not-available:balance":
		return errUnpaid("Gcore")
	}
	return nil
}

func (g *gcore) path(what string) string { return "/cloud/v1/projects/" + g.project + "/" + what }

// in is the path of what still belongs to a region there, such as volumes.
func (g *gcore) in(what, region string) string {
	return "/cloud/v1/" + what + "/" + g.project + "/" + region
}

// gcoreList returns all pages of a list. An answer without a list is an error and not an empty one: a disk nobody sees
// would be paid for ever.
func gcoreList[T any](ctx context.Context, g *gcore, path string, q url.Values) (all []T, err error) {
	q = maps.Clone(q)
	if q == nil {
		q = url.Values{}
	}
	q.Set("limit", "1000")
	for {
		q.Set("offset", strconv.Itoa(len(all)))
		var page struct {
			Count   int
			Results *[]T
		}
		if err := g.do(ctx, "GET", path, q, nil, &page); err != nil {
			return nil, err
		}
		if page.Results == nil {
			return nil, errAway(g.name).With(fmt.Errorf("%s: no results in the answer", path))
		}
		all = append(all, *page.Results...)
		if len(*page.Results) == 0 || len(all) >= page.Count {
			return all, nil
		}
	}
}

type gcoreRegion struct {
	ID      int
	Name    string `json:"display_name"`
	Country string
	State   string
	VM      bool     `json:"has_kvm"`
	Basic   bool     `json:"has_basic_vm"`
	Volumes []string `json:"available_volume_types"`
}

// volume is the type of disk a server gets: the fast one, because building apps reads and writes a lot.
func (r gcoreRegion) volume() string {
	for _, t := range []string{"ssd_hiiops", "standard"} {
		if slices.Contains(r.Volumes, t) {
			return t
		}
	}
	return ""
}

func (g *gcore) regions(ctx context.Context) ([]gcoreRegion, error) {
	all, err := gcoreList[gcoreRegion](ctx, g, "/cloud/v1/regions", url.Values{"show_volume_types": {"true"}})
	return slices.DeleteFunc(all, func(r gcoreRegion) bool { return r.State != "ACTIVE" || !r.VM && !r.Basic }), err
}

// gcoreEach asks all regions, eight at a time: the company allows 100 requests in a second.
func gcoreEach(regions []gcoreRegion, ask func(n int, r gcoreRegion) error) []error {
	var wg sync.WaitGroup
	errs, slots := make([]error, len(regions)), make(chan struct{}, 8)
	for n, r := range regions {
		slots <- struct{}{}
		wg.Go(func() { errs[n] = ask(n, r); <-slots })
	}
	wg.Wait()
	return errs
}

// check has the company go through everything it would check for a new address, without making one. That takes the same
// role as a server. A full limit says nothing about the key.
func (g *gcore) check(ctx context.Context) error {
	regions, err := g.regions(ctx)
	if err != nil {
		return err
	}
	if len(regions) == 0 {
		return errRefused(g.name, "")
	}
	err = g.do(ctx, "POST", g.path("ports"), url.Values{"dry_run": {"true"}}, map[string]any{"region_id": regions[0].ID}, nil)
	if code := refused(err).Code; code == "quota-exceeded" || strings.HasPrefix(code, "not-available") {
		return nil
	}
	return err
}

type gcoreFlavor struct {
	Name   string
	Arch   string `json:"architecture"`
	OS     string `json:"os_type"`
	Region int    `json:"region_id"`
	Cores  int    `json:"vcpus"`
	Memory int64  `json:"ram_mib"`
	Disk   int64  `json:"disk_gib"` // of a basic VM
	sort   string
}

func (f gcoreFlavor) id() string { return f.sort + "/" + f.Name }

func (f gcoreFlavor) arch() string {
	return map[string]string{"x86_64": "amd64", "aarch64": "arm64"}[f.Arch]
}

// disk is the place in gcoreDisks.
func (f gcoreFlavor) disk() int {
	switch {
	case f.Memory <= 2<<10:
		return 0
	case f.Memory <= 8<<10:
		return 1
	}
	return 2
}

// fits leaves out Windows and, of the instances, everything but the family "standard", as in "g2-standard-2-4": the
// others are for graphics, much computing, much memory or a fast network. g0 are the oldest machines there.
func (f gcoreFlavor) fits() bool {
	part := strings.Split(f.Name, "-")
	return f.arch() != "" && f.OS != "windows" && (f.sort == "basic_vms" || len(part) > 1 && part[1] == "standard" && part[0] != "g0")
}

func (g *gcore) flavors(ctx context.Context, sort string, q url.Values) ([]gcoreFlavor, error) {
	q.Set("available", "true")
	all, err := gcoreList[gcoreFlavor](ctx, g, g.path(sort+"/flavors"), q)
	for n := range all {
		all[n].sort = sort
	}
	return slices.DeleteFunc(all, func(f gcoreFlavor) bool { return !f.fits() }), err
}

type gcoreCost struct {
	Flavor   string `json:"flavor_name"`
	Region   int    `json:"region_id"`
	Currency string
	Count    int
	Monthly  float64
	Hourly   float64
}

type gcoreQuote struct {
	Currency string
	Tax      float64 `json:"tax_percent"`
	Flavor   gcoreCost
	Address  gcoreCost   `json:"external_ips"`
	Disks    []gcoreCost `json:"data_volumes"`
}

func gcoreCostID(region int, sort, flavor string) string {
	return fmt.Sprintf("%d/%s/%s", region, sort, flavor)
}

func (g *gcore) offers(ctx context.Context) (Offers, error) {
	regions, err := g.regions(ctx)
	if err != nil {
		return Offers{}, err
	}
	flavors, costs := map[int][]gcoreFlavor{}, map[string]gcoreCost{}
	for _, sort := range gcoreSorts {
		all, err := g.flavors(ctx, sort, url.Values{})
		if err != nil {
			return Offers{}, err
		}
		for _, f := range all {
			flavors[f.Region] = append(flavors[f.Region], f)
		}
		list, err := gcoreList[gcoreCost](ctx, g, g.path("pricing/"+sort+"/flavors"), nil)
		if err != nil {
			return Offers{}, err
		}
		for _, c := range list {
			costs[gcoreCostID(c.Region, sort, c.Flavor)] = c
		}
	}
	shops := make([]Offers, len(regions))
	errs := gcoreEach(regions, func(n int, r gcoreRegion) (err error) {
		shops[n], err = g.shop(ctx, r, flavors[r.ID], costs)
		return err
	})
	o, sizes := Offers{}, map[string]Size{}
	for _, s := range shops {
		if len(s.Sizes) == 0 || o.Currency != "" && s.Currency != o.Currency {
			continue
		}
		o.Currency = s.Currency
		o.Places = append(o.Places, s.Places...)
		o.Systems = append(o.Systems, s.Systems...)
		for _, z := range s.Sizes {
			if had, ok := sizes[z.ID]; ok {
				maps.Copy(had.Prices, z.Prices)
			} else {
				sizes[z.ID] = z
			}
		}
	}
	for _, id := range slices.Sorted(maps.Keys(sizes)) {
		o.Sizes = append(o.Sizes, sizes[id])
	}
	slices.SortFunc(o.Systems, func(a, b System) int { return strings.Compare(a.ID, b.ID) })
	o.Systems = slices.Compact(o.Systems)
	// A region that does not answer has nothing to offer right now; the others still do.
	for _, err := range errs {
		if err != nil && len(o.Places) == 0 {
			return Offers{}, err
		}
	}
	return o, nil
}

// shop is what one region has. One question for the price of a server tells what the address and the disks cost there.
func (g *gcore) shop(ctx context.Context, r gcoreRegion, flavors []gcoreFlavor, costs map[string]gcoreCost) (Offers, error) {
	place, volume := strconv.Itoa(r.ID), r.volume()
	flavors = slices.DeleteFunc(slices.Clone(flavors), func(f gcoreFlavor) bool {
		return costs[gcoreCostID(r.ID, f.sort, f.Name)].Monthly <= 0 || f.sort == "instances" && volume == ""
	})
	if len(flavors) == 0 {
		return Offers{}, nil
	}
	images, err := g.images(ctx, place)
	if err != nil {
		return Offers{}, err
	}
	first := flavors[len(flavors)-1] // an instance, if there is one
	ask := map[string]any{"region_id": r.ID, "flavor_name": first.Name, "interfaces": []any{map[string]any{}}}
	if first.sort == "instances" {
		var disks []any
		for _, size := range gcoreDisks {
			disks = append(disks, map[string]any{"size": size, "type": volume})
		}
		ask["data_volumes"] = disks
	}
	var q gcoreQuote
	if err := g.do(ctx, "POST", g.path("pricing/"+first.sort), nil, ask, &q); err != nil {
		return Offers{}, err
	}
	if q.Address.Count != 1 || first.sort == "instances" && len(q.Disks) != len(gcoreDisks) {
		return Offers{}, nil // without them no price would be complete
	}
	// This answer holds the tax. The documentation does not say whether the list of flavors does too, so we compare.
	tax := 1.0
	if q.Flavor.Monthly > costs[gcoreCostID(r.ID, first.sort, first.Name)].Monthly*1.005 {
		tax += q.Tax / 100
	}
	o := Offers{Currency: q.Currency, Places: []Place{{ID: place, Name: r.Name, Country: r.Country}}}
	for _, i := range images {
		o.Systems = append(o.Systems, System{ID: i.system(), Name: systemName(i.system())})
	}
	for _, f := range flavors {
		if !slices.ContainsFunc(images, func(i gcoreImage) bool { return i.Arch == f.Arch }) {
			continue
		}
		c, disk := costs[gcoreCostID(r.ID, f.sort, f.Name)], f.Disk
		month, hour := c.Monthly*tax+q.Address.Monthly, c.Hourly*tax+q.Address.Hourly
		if f.sort == "instances" {
			disk = gcoreDisks[f.disk()]
			month, hour = month+q.Disks[f.disk()].Monthly, hour+q.Disks[f.disk()].Hourly
		}
		o.Sizes = append(o.Sizes, Size{ID: f.id(), Name: f.Name, Cores: f.Cores, Memory: f.Memory << 20, Disk: disk * gb, Arch: f.arch(), Own: f.sort == "instances",
			Prices: map[string]Price{place: {Month: strconv.FormatFloat(month, 'f', 2, 64), Hour: strings.TrimRight(strings.TrimRight(strconv.FormatFloat(hour, 'f', 6, 64), "0"), ".")}}})
	}
	return o, nil
}

type gcoreImage struct {
	ID, Name, Status string
	Arch             string  `json:"architecture"`
	Distro           string  `json:"os_distro"`
	Version          string  `json:"os_version"`
	Metal            bool    `json:"is_baremetal"`
	GPU              *string `json:"gpu_driver"`
}

func (i gcoreImage) system() string { return systemID(i.Distro, i.Version) }

// images returns the company's own images of the systems we offer. The plain one has the shortest name and comes first.
func (g *gcore) images(ctx context.Context, region string) ([]gcoreImage, error) {
	all, err := gcoreList[gcoreImage](ctx, g, g.in("images", region), url.Values{"visibility": {"public"}})
	all = slices.DeleteFunc(all, func(i gcoreImage) bool { return i.system() == "" || i.Metal || i.GPU != nil || i.Status != "active" })
	slices.SortStableFunc(all, func(a, b gcoreImage) int { return len(a.Name) - len(b.Name) })
	return all, err
}

// create makes the parts one after the other and then the server from them. It waits until the company has built it:
// before that nobody knows whether there is room for it, and without room everything has to go again.
func (g *gcore) create(ctx context.Context, w wish) (machine, error) {
	sort, _, _ := strings.Cut(w.Size, "/")
	order, err := g.parts(ctx, sort, w)
	if err == nil {
		var made struct{ Tasks []string }
		if err = g.do(ctx, "POST", g.path(sort), nil, order, &made); err != nil && refused(err).Status/100 != 4 {
			return machine{}, err // the server may exist
		}
		if err == nil {
			if _, err = g.wait(ctx, made.Tasks); refused(err).Code != gcoreFailed {
				return machine{ID: w.Place + "/" + w.Mark}, nil
			}
		}
	}
	// Half a server is of no use to anybody, and costs money. What cannot be deleted now is found by find.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
	defer cancel()
	_ = g.remove(ctx, w.Place+"/"+w.Mark)
	return machine{}, err
}

// parts makes what a server needs there and returns the order for it. What costs nothing comes first.
func (g *gcore) parts(ctx context.Context, sort string, w wish) (map[string]any, error) {
	_, name, _ := strings.Cut(w.Size, "/")
	region, err := strconv.Atoi(w.Place)
	if err != nil || !slices.Contains(gcoreSorts, sort) {
		return nil, errSoldOut(g.name)
	}
	flavors, err := g.flavors(ctx, sort, url.Values{"region_ids": {w.Place}, "name[exact]": {name}})
	if err != nil {
		return nil, err
	}
	if len(flavors) == 0 {
		return nil, errSoldOut(g.name)
	}
	images, err := g.images(ctx, w.Place)
	if err != nil {
		return nil, err
	}
	n := slices.IndexFunc(images, func(i gcoreImage) bool { return i.system() == w.System && i.Arch == flavors[0].Arch })
	if n < 0 {
		return nil, core.Conflict("system_missing", core.Tf("%s has no %s for this size at this place. Choose another system or another place.", "%s bu yerde bu boyut için %s sunmuyor. Başka bir sistem ya da yer seçin.", g.name, systemName(w.System)))
	}
	host := w.Name
	if len(host) < 3 { // the shortest name they take
		host += "-server"
	}
	tags := map[string]string{gcoreTag: w.Mark}
	order := map[string]any{"region_id": region, "flavor_name": name, "name": host, "tags": tags, "user_data": base64.StdEncoding.EncodeToString([]byte(w.Script))}
	if order["ssh_key_id"], err = g.key(ctx, w); err != nil {
		return nil, err
	}
	// Unless told otherwise they open 22 and the ports of Windows, but neither 80 nor 443. The last rule lets the server
	// itself reach everybody.
	rules := []map[string]any{{"direction": "egress", "ethertype": "IPv4", "remote_ip_prefix": "0.0.0.0/0"}}
	for _, port := range []int{22, 80, 443} {
		rules = append(rules, map[string]any{"direction": "ingress", "ethertype": "IPv4", "protocol": "tcp", "port_range_min": port, "port_range_max": port, "remote_ip_prefix": "0.0.0.0/0"})
	}
	group, err := g.make(ctx, "/cloud/v2/security_groups/"+g.project+"/"+w.Place, "security_groups", map[string]any{"name": w.Mark, "rules": rules, "tags": tags})
	if err != nil {
		return nil, err
	}
	// A port without a network gets a public address. There they refuse a word about its security, and filter as always.
	port, err := g.make(ctx, g.path("ports"), "ports", map[string]any{"region_id": region, "security_group_ids": []string{group}, "tags": tags})
	if err != nil {
		return nil, err
	}
	order["interfaces"] = []any{map[string]any{"port_id": port}}
	if sort == "basic_vms" {
		order["image_id"] = images[n].ID
		return order, nil
	}
	regions, err := g.regions(ctx)
	if err != nil {
		return nil, err
	}
	at := slices.IndexFunc(regions, func(r gcoreRegion) bool { return r.ID == region && r.volume() != "" })
	if at < 0 {
		return nil, errSoldOut(g.name)
	}
	order["boot_volume_id"], err = g.make(ctx, g.in("volumes", w.Place), "volumes", map[string]any{"source": "image", "image_id": images[n].ID, "name": w.Mark,
		"size": gcoreDisks[flavors[0].disk()], "type_name": regions[at].volume(), "tags": tags})
	return order, err
}

type gcoreNamed struct {
	ID, Name, State string
	Public          string `json:"public_key"`
}

// key returns the ID of our key there. The same one may be there from another server, and is used again then.
func (g *gcore) key(ctx context.Context, w wish) (string, error) {
	path := "/cloud/v1/ssh_keys/" + g.project
	all, err := gcoreList[gcoreNamed](ctx, g, path, nil)
	if err != nil {
		return "", err
	}
	for _, k := range all {
		if strings.TrimSpace(k.Public) == strings.TrimSpace(w.Key) && k.State == "ACTIVE" {
			return k.ID, nil
		}
	}
	var made gcoreNamed
	err = g.do(ctx, "POST", path, nil, map[string]any{"name": w.Mark, "public_key": w.Key, "shared_in_project": false}, &made)
	return made.ID, err
}

const gcoreFailed = "task-failed" // our own code for work that was accepted and did not succeed

// wait waits until the company has done its work, and returns what it made.
func (g *gcore) wait(ctx context.Context, tasks []string) (map[string]json.RawMessage, error) {
	made := map[string]json.RawMessage{}
	for _, id := range tasks {
		if err := until(ctx, func() (bool, error) {
			var t struct {
				State, Error string
				Created      map[string]json.RawMessage `json:"created_resources"`
			}
			if err := g.do(ctx, "GET", "/cloud/v1/tasks/"+url.PathEscape(id), nil, nil, &t); err != nil {
				return false, err
			}
			if t.State == "ERROR" {
				no := &refusal{Status: http.StatusConflict, Code: gcoreFailed, Said: t.Error}
				if strings.Contains(strings.ToLower(t.Error), "no valid host") { // OpenStack, on which they build, says so when there is no room
					return false, errSoldOut(g.name).With(no)
				}
				return false, errRefused(g.name, t.Error).With(no)
			}
			maps.Copy(made, t.Created)
			return t.State == "FINISHED", nil
		}); err != nil {
			return nil, err
		}
	}
	return made, nil
}

// make orders one part and returns its ID.
func (g *gcore) make(ctx context.Context, path, field string, in any) (string, error) {
	var t struct{ Tasks []string }
	if err := g.do(ctx, "POST", path, nil, in, &t); err != nil {
		return "", err
	}
	made, err := g.wait(ctx, t.Tasks)
	if err != nil {
		return "", err
	}
	var ids []string
	if err := json.Unmarshal(made[field], &ids); err != nil || len(ids) == 0 {
		return "", errAway(g.name).With(fmt.Errorf("no %s in the finished task: %v", field, err))
	}
	return ids[0], nil
}

type gcoreServer struct {
	ID, Status string
	Region     int `json:"region_id"`
	Tags       map[string]string
	Interfaces []struct {
		IPs []struct {
			IP string `json:"ip_address"`
		} `json:"ip_assignments"`
	}
	sort string
}

func (v gcoreServer) machine() machine {
	m := machine{ID: strconv.Itoa(v.Region) + "/" + v.Tags[gcoreTag], Running: v.Status == "active"}
	for _, i := range v.Interfaces {
		for _, a := range i.IPs {
			if ip, err := netip.ParseAddr(a.IP); err == nil && ip.Is4() && !ip.IsPrivate() && m.Address == "" {
				m.Address = a.IP
			}
		}
	}
	return m
}

// gcoreMarked asks a list that goes over all regions for what carries the mark. region "" = everywhere.
func gcoreMarked(mark, region string) url.Values {
	q := url.Values{"tags[" + gcoreTag + "]": {mark}}
	if region != "" {
		q.Set("region_ids", region)
	}
	return q
}

func (g *gcore) servers(ctx context.Context, mark, region string) (all []gcoreServer, err error) {
	for _, sort := range gcoreSorts {
		list, err := gcoreList[gcoreServer](ctx, g, g.path(sort), gcoreMarked(mark, region))
		if err != nil {
			return nil, err
		}
		for _, v := range list {
			if v.sort = sort; v.Tags[gcoreTag] == mark && v.Status != "deleted" {
				all = append(all, v)
			}
		}
	}
	return all, nil
}

// gcoreLeft is an address or a disk. path is "" as long as it cannot be deleted.
type gcoreLeft struct {
	region int
	path   string
}

func (g *gcore) ports(ctx context.Context, mark, region string) (left []gcoreLeft, err error) {
	all, err := gcoreList[struct {
		ID     string
		Region int `json:"region_id"`
		Tags   map[string]string
		On     *struct{} `json:"attached_to"`
	}](ctx, g, g.path("ports"), gcoreMarked(mark, region))
	for _, p := range all {
		if p.Tags[gcoreTag] != mark {
			continue
		}
		l := gcoreLeft{region: p.Region}
		if p.On == nil {
			l.path = g.path("ports/" + p.ID)
		}
		left = append(left, l)
	}
	return left, err
}

func (g *gcore) volumes(ctx context.Context, mark, region string) (left []gcoreLeft, err error) {
	type tag struct{ Key, Value string }
	all, err := gcoreList[struct {
		ID, Status string
		Region     int `json:"region_id"`
		Tags       []tag
	}](ctx, g, g.in("volumes", region), url.Values{"tag_key": {gcoreTag}})
	for _, v := range all {
		if !slices.Contains(v.Tags, tag{gcoreTag, mark}) {
			continue
		}
		l := gcoreLeft{region: v.Region}
		if v.Status == "available" || strings.HasPrefix(v.Status, "error") {
			l.path = g.in("volumes", region) + "/" + v.ID
		}
		left = append(left, l)
	}
	return left, err
}

// find also returns an address or a disk that has no server, as a machine: look says that it is gone, and remove deletes
// what is left.
func (g *gcore) find(ctx context.Context, mark string) (found []machine, err error) {
	all, err := g.servers(ctx, mark, "")
	for _, v := range all {
		found = append(found, v.machine())
	}
	if err != nil || len(found) > 0 {
		return found, err
	}
	left, err := g.ports(ctx, mark, "")
	if err != nil {
		return nil, err
	}
	regions, err := g.regions(ctx)
	if err != nil {
		return nil, err
	}
	disks := make([][]gcoreLeft, len(regions))
	for _, err := range gcoreEach(regions, func(n int, r gcoreRegion) (err error) {
		disks[n], err = g.volumes(ctx, mark, strconv.Itoa(r.ID))
		return err
	}) {
		if err != nil {
			return nil, err
		}
	}
	for _, l := range append(left, slices.Concat(disks...)...) {
		m := machine{ID: strconv.Itoa(l.region) + "/" + mark}
		if !slices.Contains(found, m) {
			found = append(found, m)
		}
	}
	return found, nil
}

func (g *gcore) look(ctx context.Context, id string) (machine, error) {
	region, mark, _ := strings.Cut(id, "/")
	all, err := g.servers(ctx, mark, region)
	switch {
	case err != nil:
		return machine{}, err
	case len(all) == 0:
		return machine{}, errGone
	case all[0].Status == "error":
		return machine{}, core.Conflict("server_broken", core.Tf("%s could not start this server. Delete it and order it again.", "%s bu sunucuyu başlatamadı. Silin ve yeniden sipariş edin.", g.name))
	}
	return all[0].machine(), nil
}

// building tells whether the company is still making a part of a server in this region. No list shows it before, and it
// may be ours: the answer that named the task can get lost. A role that may not see the tasks is no reason to stop.
func (g *gcore) building(ctx context.Context, region string) (bool, error) {
	all, err := gcoreList[struct {
		Type string `json:"task_type"`
	}](ctx, g, "/cloud/v1/tasks", url.Values{"project_id": {g.project}, "region_id": {region}, "state": {"NEW", "RUNNING"}})
	if refused(err).Status == http.StatusForbidden {
		return false, nil
	}
	for _, t := range all {
		if slices.Contains([]string{"create_vm", "create_basic_vm", "create_port", "create_volume"}, t.Type) {
			return true, nil
		}
	}
	return false, err
}

// remove deletes the server, then the disk and the address that carry its mark, and at last the rules for the ports and
// the key, which cost nothing. The company could delete everything that is attached in one go, but that may be a disk
// with which somebody has other plans. The address goes last: a list of all regions shows it, so find sees what is left.
func (g *gcore) remove(ctx context.Context, id string) error {
	region, mark, _ := strings.Cut(id, "/")
	if err := until(ctx, func() (bool, error) {
		busy, err := g.building(ctx, region) // first: what is done after this question is in the lists
		if err != nil {
			return false, err
		}
		servers, err := g.servers(ctx, mark, region)
		if err != nil {
			return false, err
		}
		for _, v := range servers {
			if v.Status == "deleting" {
				continue
			}
			if err := g.drop(ctx, g.path(v.sort+"/"+v.ID)); err != nil {
				return false, err
			}
		}
		if len(servers) > 0 {
			return false, nil
		}
		ports, err := g.ports(ctx, mark, region)
		if err != nil {
			return false, err
		}
		disks, err := g.volumes(ctx, mark, region)
		if err != nil {
			return false, err
		}
		left := append(disks, ports...)
		for _, l := range left {
			if l.path == "" {
				continue
			}
			if err := g.drop(ctx, l.path); err != nil {
				return false, err
			}
		}
		return !busy && len(left) == 0, nil
	}); err != nil {
		return err
	}
	for _, path := range []string{g.in("securitygroups", region), "/cloud/v1/ssh_keys/" + g.project} {
		all, err := gcoreList[gcoreNamed](ctx, g, path, url.Values{"name": {mark}})
		if err != nil {
			return err
		}
		for _, x := range all {
			if x.Name != mark {
				continue
			}
			if err := g.drop(ctx, path+"/"+x.ID); err != nil {
				return err
			}
		}
	}
	return nil
}

// drop deletes one thing and waits until that is done. It forgives that the thing is gone, busy or in use: remove looks
// again at everything that costs money.
func (g *gcore) drop(ctx context.Context, path string) error {
	var t struct{ Tasks []string }
	err := g.do(ctx, "DELETE", path, nil, nil, &t)
	if no := refused(err); no.Status == http.StatusNotFound || no.Status == http.StatusConflict || no.Code == "resource-in-use" {
		return nil
	}
	if err != nil {
		return err
	}
	_, err = g.wait(ctx, t.Tasks)
	return err
}
