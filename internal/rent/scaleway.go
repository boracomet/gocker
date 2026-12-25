package rent

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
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
	scalewayStepApp    = core.T("Open “IAM & API keys” in the menu at the top right. On the tab “Applications”, click “Create application”, give it a name and create it.", "Sağ üstteki menüden “IAM & API keys” sayfasını açın. “Applications” sekmesinde “Create application” düğmesine tıklayın, bir ad verin ve oluşturun.")
	scalewayStepPolicy = core.T("On the tab “Policies”, click “Create policy” and choose the new application as its principal.", "“Policies” sekmesinde “Create policy” düğmesine tıklayın ve “principal” olarak yeni uygulamayı seçin.")
	scalewayStepKey    = core.T("Click “Create policy”. Then, on the tab “API keys”, click “Generate API key”, choose the application as the bearer, “Never” as the expiration and “No, skip for now” for Object Storage. Copy the secret key. With a key that has run out, Gocker could no longer delete your servers or change names.", "“Create policy” düğmesine tıklayın. Sonra “API keys” sekmesinde “Generate API key” düğmesine tıklayın, “bearer” olarak uygulamayı, “expiration” için “Never”, Object Storage için “No, skip for now” seçeneğini seçin. Gizli anahtarı (secret key) kopyalayın. Süresi dolan bir anahtarla Gocker artık sunucularınızı silemez ve adları değiştiremez.")
)

var scalewayKind = &kind{
	ID: "scaleway", Name: "Scaleway", Net: true,
	Base: "https://api.scaleway.com",
	Make: "https://console.scaleway.com/iam/api-keys",
	Fields: []Field{
		{ID: "secret", Label: core.T("Secret key", "Gizli anahtar"), Secret: true,
			Help: core.T("Scaleway shows it once, when the key is made. The access key beside it is not needed.", "Scaleway bunu yalnızca anahtar oluşturulurken bir kez gösterir. Yanındaki erişim anahtarı (access key) gerekmez.")},
		{ID: "project", Label: core.T("Project ID", "Proje kimliği (Project ID)"), Example: "b4bd99e0-b389-11ed-afa1-0242ac120002", Only: forServers,
			Help: core.T("The servers are opened in this project. You find its ID at console.scaleway.com/project/settings.", "Sunucular bu projede açılır. Kimliğini console.scaleway.com/project/settings adresinde bulursunuz.")},
	},
	Steps: []core.Text{scalewayStepApp, scalewayStepPolicy,
		core.T("Add a rule: “Allow”, then the permission sets “InstancesFullAccess” and “BlockStorageFullAccess”, then “Specific projects” with your project. Click “Confirm rule”.", "Bir kural ekleyin: “Allow”, ardından “InstancesFullAccess” ve “BlockStorageFullAccess” izinleri, ardından “Specific projects” ile projeniz. “Confirm rule” düğmesine tıklayın."),
		scalewayStepKey},
	Note: core.T("The price holds the server, its disk and its public IPv4 address. Traffic costs nothing extra. Scaleway bills by the hour; a month is counted as 730 hours. Some larger sizes can only be opened after you proved your identity there. Scaleway blocks outgoing mail (ports 25, 465 and 587) until you allow it there. Disks, addresses and snapshots that you add at Scaleway yourself stay there when the server is deleted, and go on costing money.", "Fiyat; sunucuyu, diskini ve genel IPv4 adresini içerir. Trafik için ek ücret alınmaz. Scaleway saatlik ücret alır; bir ay 730 saat sayılır. Bazı büyük boyutlar ancak orada kimliğinizi doğruladıktan sonra açılabilir. Scaleway, siz orada izin verene kadar giden e-postayı (25, 465 ve 587 numaralı portlar) engeller. Scaleway'de kendiniz eklediğiniz diskler, adresler ve anlık görüntüler (snapshot) sunucu silindiğinde orada kalır ve ücretlendirilmeye devam eder."),
	open: func(k key, base string, c *http.Client) (company, error) {
		token := strings.TrimSpace(k["secret"])
		return &scaleway{project: strings.TrimSpace(k["project"]), wire: wire{name: "Scaleway", base: base, http: c, words: scalewayWords, means: scalewayMeans,
			sign: func(r *http.Request, _ []byte) error { r.Header.Set("X-Auth-Token", token); return nil }}}, nil
	},

	names: scalewayNames,
	NSteps: []core.Text{scalewayStepApp, scalewayStepPolicy,
		core.T("Add a rule for your domains: “Allow”, then the permission set “DomainsDNSFullAccess”, then “Specific projects” with the project that holds them. Click “Confirm rule”.", "Alan adlarınız için bir kural ekleyin: “Allow”, ardından “DomainsDNSFullAccess” izni, ardından “Specific projects” ile alan adlarınızın bulunduğu proje. “Confirm rule” düğmesine tıklayın."),
		scalewayStepKey},
}

// scaleway keeps everything apart by zone. The ID of a machine is "zone/server/mark": the mark leads to the disk and the
// address, which outlive the server there, even when the server itself is gone already.
type scaleway struct {
	wire
	project string
}

// The API has no list of its zones. These are the ones its description names for servers.
var scalewayZones = []Place{
	{"fr-par-1", "Paris 1", "FR"}, {"fr-par-2", "Paris 2", "FR"}, {"fr-par-3", "Paris 3", "FR"},
	{"nl-ams-1", "Amsterdam 1", "NL"}, {"nl-ams-2", "Amsterdam 2", "NL"}, {"nl-ams-3", "Amsterdam 3", "NL"},
	{"pl-waw-1", "Warsaw 1", "PL"}, {"pl-waw-2", "Warsaw 2", "PL"}, {"pl-waw-3", "Warsaw 3", "PL"},
	{"it-mil-1", "Milan 1", "IT"},
}

func scalewayWords(_ int, body []byte) (code, said string) {
	var no struct{ Type, Message string }
	_ = json.Unmarshal(body, &no)
	return no.Type, no.Message
}

// scalewayMeans goes by single words: the documentation names quotas_exceeded and out_of_stock, but not everywhere, and
// a full quota also comes as a 403.
func scalewayMeans(_ int, code, said string) *core.Error {
	all := strings.ToLower(code + " " + said)
	switch {
	case strings.Contains(all, "quota"):
		return errLimit("Scaleway")
	case strings.Contains(all, "out_of_stock"), strings.Contains(all, "out of stock"):
		return errSoldOut("Scaleway")
	case strings.Contains(all, "payment method"):
		return errUnpaid("Scaleway")
	}
	return nil
}

func scalewayPath(zone, what string) string { return "/instance/v1/zones/" + zone + "/" + what }

func scalewayDisks(zone string) string { return "/block/v1/zones/" + zone + "/volumes" }

// scalewayGet returns one field of an answer. An answer without it is an error and not an empty list: a disk nobody sees
// would be paid for ever.
func scalewayGet[T any](ctx context.Context, s *scaleway, path string, q url.Values, field string) (out T, err error) {
	var all map[string]json.RawMessage
	if err = s.do(ctx, "GET", path, q, nil, &all); err != nil {
		return out, err
	}
	if err = json.Unmarshal(all[field], &out); err != nil {
		return out, errAway(s.name).With(fmt.Errorf("%s in the answer: %w", field, err))
	}
	return out, nil
}

// scalewayPages calls get for one page after the other until one is not full.
func scalewayPages(path string, q url.Values, get func(q url.Values) (int, error)) error {
	const full = 100
	q = maps.Clone(q)
	if q == nil {
		q = url.Values{}
	}
	if strings.HasPrefix(path, "/instance/") {
		q.Set("per_page", strconv.Itoa(full))
	} else {
		q.Set("page_size", strconv.Itoa(full))
	}
	for page := 1; ; page++ {
		q.Set("page", strconv.Itoa(page))
		if n, err := get(q); err != nil || n < full {
			return err
		}
	}
}

func scalewayList[T any](ctx context.Context, s *scaleway, path string, q url.Values, field string) (all []T, err error) {
	err = scalewayPages(path, q, func(q url.Values) (int, error) {
		part, err := scalewayGet[[]T](ctx, s, path, q, field)
		all = append(all, part...)
		return len(part), err
	})
	return all, err
}

func scalewayMap[T any](ctx context.Context, s *scaleway, path string) (map[string]T, error) {
	all := map[string]T{}
	return all, scalewayPages(path, nil, func(q url.Values) (int, error) {
		part, err := scalewayGet[map[string]T](ctx, s, path, q, "servers")
		maps.Copy(all, part)
		return len(part), err
	})
}

// everywhere asks all zones at once.
func (s *scaleway) everywhere(ask func(n int, zone string) error) []error {
	var wg sync.WaitGroup
	errs := make([]error, len(scalewayZones))
	for n, z := range scalewayZones {
		wg.Go(func() { errs[n] = ask(n, z.ID) })
	}
	wg.Wait()
	return errs
}

// check reads the servers and the disks: a key that may not do that could open a server and never delete its disk.
func (s *scaleway) check(ctx context.Context) error {
	zone := scalewayZones[0].ID
	if _, err := scalewayGet[[]scalewayServer](ctx, s, scalewayPath(zone, "servers"), url.Values{"project": {s.project}, "per_page": {"1"}}, "servers"); err != nil {
		return err
	}
	_, err := scalewayGet[[]scalewayDisk](ctx, s, scalewayDisks(zone), url.Values{"project_id": {s.project}, "include_deleted": {"false"}, "page_size": {"1"}}, "volumes")
	return err
}

type scalewayType struct {
	Arch         string
	Cores        int   `json:"ncpus"`
	Memory       int64 `json:"ram"`
	GPU          int
	Ended        bool `json:"end_of_service"`
	SKU          string
	Capabilities struct {
		Block bool `json:"block_storage"`
	}
}

type scalewayProduct struct {
	SKU   string
	Price struct {
		Retail struct {
			Currency string `json:"currency_code"`
			Units    int64
			Nanos    int64
		} `json:"retail_price"`
	}
	Properties struct {
		Hardware struct{ CPU struct{ Shared bool } }
		Instance struct{ Range string }
	}
	Per struct {
		Unit string
		Size int64
	} `json:"unit_of_measure"`
}

// costs is the price for an hour in billionths, and false when it is not a price in euros for one of this unit.
func (p scalewayProduct) costs(unit string) (int64, bool) {
	r := p.Price.Retail
	return r.Units*1e9 + r.Nanos, p.Per.Unit == unit && p.Per.Size == 1 && r.Currency == "EUR"
}

// scalewayDiskGB is how large the system disk is made. The company sells it by the gigabyte beside the server and leaves
// the size to us: ten for each gigabyte of memory, but enough for a few images and not more than a small company needs.
func scalewayDiskGB(memory int64) int64 { return min(max(memory/gb*10, 20), 80) }

func (s *scaleway) offers(ctx context.Context) (Offers, error) {
	found := make([][]Size, len(scalewayZones))
	errs := s.everywhere(func(n int, zone string) (err error) { found[n], err = s.sizes(ctx, zone); return err })
	o, sizes := Offers{Currency: "EUR"}, map[string]*Size{}
	for n, zone := range scalewayZones {
		if len(found[n]) > 0 {
			o.Places = append(o.Places, zone)
		}
		for _, z := range found[n] {
			if had := sizes[z.ID]; had != nil {
				maps.Copy(had.Prices, z.Prices)
			} else {
				sizes[z.ID] = &z
			}
		}
	}
	// A zone that does not answer has nothing to offer right now; the others still do.
	if len(o.Places) == 0 {
		for _, err := range errs {
			if err != nil {
				return Offers{}, err
			}
		}
	}
	for _, id := range slices.Sorted(maps.Keys(sizes)) {
		o.Sizes = append(o.Sizes, *sizes[id])
	}
	labels, err := s.labels(ctx)
	for id := range labels {
		o.Systems = append(o.Systems, System{ID: id, Name: systemName(id)})
	}
	return o, err
}

// sizes returns what one zone has. The price in the list of types is always 0, so prices come from the catalog. Left out
// is what the catalog calls "GPU" or "Specialized", which are the families for computing and for large memory, and what
// brings a Windows licence along.
func (s *scaleway) sizes(ctx context.Context, zone string) (out []Size, err error) {
	types, err := scalewayMap[scalewayType](ctx, s, scalewayPath(zone, "products/servers"))
	if err != nil {
		return nil, err
	}
	stock, err := scalewayMap[struct{ Availability string }](ctx, s, scalewayPath(zone, "products/servers/availability"))
	if err != nil {
		return nil, err
	}
	list, err := scalewayList[scalewayProduct](ctx, s, "/product-catalog/v2alpha1/public-catalog/products", url.Values{"zone": {zone}, "status": {"general_availability"}}, "products")
	if err != nil {
		return nil, err
	}
	products := map[string]scalewayProduct{}
	for _, p := range list {
		products[p.SKU] = p
	}
	address, ok := products["/network/ipam/ipv4/"+zone].costs("ip")
	disk, ok2 := products["/storage/block/volume-low-latency-5k/"+zone].costs("gigabyte")
	if !ok || !ok2 {
		return nil, nil // without them no price would be complete
	}
	for id, t := range types {
		arch := map[string]string{"x86_64": "amd64", "arm64": "arm64"}[t.Arch]
		p := products[t.SKU]
		hour, ok := p.costs("hour")
		now, usual := stock[id].Availability, p.Properties.Instance.Range
		if !ok || arch == "" || t.GPU > 0 || t.Ended || !t.Capabilities.Block || strings.HasSuffix(id, "-WIN") ||
			usual != "General Purpose" && usual != "Development" || now != "available" && now != "scarce" {
			continue
		}
		size := scalewayDiskGB(t.Memory)
		hour += address + size*disk
		cents := (hour*730 + 5e6) / 1e7
		out = append(out, Size{ID: id, Name: id, Cores: t.Cores, Memory: t.Memory, Disk: size * 1e9, Arch: arch, Own: !p.Properties.Hardware.CPU.Shared,
			Prices: map[string]Price{zone: {Month: fmt.Sprintf("%d.%02d", cents/100, cents%100), Hour: strings.TrimRight(strings.TrimRight(fmt.Sprintf("%d.%09d", hour/1e9, hour%1e9), "0"), ".")}}})
	}
	return out, nil
}

// labels returns what the company calls its systems, by our ID. The name begins with system and version, as in "Ubuntu
// 24.04 Noble Numbat".
func (s *scaleway) labels(ctx context.Context) (map[string]string, error) {
	images, err := scalewayList[struct{ Label, Name string }](ctx, s, "/marketplace/v2/images", url.Values{"include_eol": {"false"}}, "images")
	out := map[string]string{}
	for _, i := range images {
		if f := strings.Fields(i.Name); len(f) > 1 && systemID(f[0], f[1]) != "" && !strings.Contains(i.Label, "gpu") {
			out[systemID(f[0], f[1])] = i.Label
		}
	}
	return out, err
}

type scalewayServer struct {
	ID        string
	Project   string
	State     string
	Tags      []string
	PublicIPs []struct{ Address, Family string } `json:"public_ips"`
	Volumes   map[string]struct {
		ID, Name string
		Type     string `json:"volume_type"`
	}
}

// local names the disks that live inside the machine the server runs on. We order none.
func (v scalewayServer) local() (names []string) {
	for _, n := range slices.Sorted(maps.Keys(v.Volumes)) {
		if d := v.Volumes[n]; d.Type != "" && d.Type != "sbs_volume" {
			names = append(names, cmp.Or(d.Name, d.ID))
		}
	}
	return names
}

type scalewayDisk struct{ ID, Name, Status string }

func (v scalewayServer) machine(zone, mark string) machine {
	m := machine{ID: zone + "/" + v.ID + "/" + mark, Running: v.State == "running"}
	for _, ip := range v.PublicIPs {
		if ip.Family == "inet" {
			m.Address = ip.Address
		}
	}
	return m
}

// create orders the server first and the address after it, so that find leads to everything. The server is made switched
// off; it gets its script and is then started.
func (s *scaleway) create(ctx context.Context, w wish) (machine, error) {
	labels, err := s.labels(ctx)
	if err != nil {
		return machine{}, err
	}
	if labels[w.System] == "" {
		return machine{}, errRefused(s.name, systemName(w.System)+"?")
	}
	kinds, err := scalewayMap[scalewayType](ctx, s, scalewayPath(w.Place, "products/servers"))
	if err != nil {
		return machine{}, err
	}
	if kinds[w.Size].Memory == 0 {
		return machine{}, errSoldOut(s.name)
	}
	order := map[string]any{
		"name": w.Name, "project": s.project, "commercial_type": w.Size, "image": labels[w.System], "dynamic_ip_required": false,
		// The way the company knows for a key that belongs to one server alone. Its own program writes authorized_keys anew at every start.
		"tags":    []string{w.Mark, "AUTHORIZED_KEY=" + strings.ReplaceAll(w.Key, " ", "_")},
		"volumes": map[string]any{"0": map[string]any{"name": w.Mark, "size": scalewayDiskGB(kinds[w.Size].Memory) * 1e9, "volume_type": "sbs_volume"}},
	}
	group, err := s.ports(ctx, w)
	if err != nil {
		return machine{}, err
	}
	if group != "" {
		order["security_group"] = group
	}
	var made struct{ Server scalewayServer }
	err = s.do(ctx, "POST", scalewayPath(w.Place, "servers"), nil, order, &made)
	switch {
	case err == nil:
		return s.finish(ctx, w, made.Server)
	case refused(err).Status/100 != 4:
		// The server may exist. Without its address and its script it would never run, and somebody would wait for it.
		if all, e := s.marked(ctx, w.Place, w.Mark); e == nil && len(all) == 1 {
			_, _ = s.finish(ctx, w, all[0])
		}
	case group != "":
		_ = s.do(ctx, "DELETE", scalewayPath(w.Place, "security_groups/"+group), nil, nil, nil)
	}
	return machine{}, err
}

// finish gives a new server what it needs and starts it.
func (s *scaleway) finish(ctx context.Context, w wish, v scalewayServer) (m machine, err error) {
	m = v.machine(w.Place, w.Mark)
	_ = s.claim(ctx, w.Place, w.Mark, v.Volumes["0"].ID) // remove does it again before the server goes
	if m.Address, err = s.start(ctx, w, v.ID); err != nil {
		// Half a server is of no use to anybody, and costs money. What cannot be deleted now is found by find.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
		defer cancel()
		_ = s.remove(ctx, m.ID)
		return machine{}, err
	}
	return m, nil
}

func (s *scaleway) start(ctx context.Context, w wish, id string) (address string, err error) {
	var made struct{ IP struct{ Address string } }
	if err := s.do(ctx, "POST", scalewayPath(w.Place, "ips"), nil, map[string]any{"project": s.project, "server": id, "type": "routed_ipv4", "tags": []string{w.Mark}}, &made); err != nil {
		return "", err
	}
	// The script goes there as it is and not as JSON. The signature is the last to touch a request.
	raw := s.wire
	raw.sign = func(r *http.Request, body []byte) error {
		r.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader(w.Script)), nil }
		r.Body, _ = r.GetBody()
		r.ContentLength = int64(len(w.Script))
		r.Header.Set("Content-Type", "text/plain")
		return s.sign(r, body)
	}
	if err := raw.do(ctx, "PATCH", scalewayPath(w.Place, "servers/"+id+"/user_data/cloud-init"), nil, nil, nil); err != nil {
		return "", err
	}
	return made.IP.Address, s.do(ctx, "POST", scalewayPath(w.Place, "servers/"+id+"/action"), nil, map[string]any{"action": "poweron"}, nil)
}

type scalewayGroup struct {
	ID      string
	Tags    []string
	Default bool   `json:"project_default"`
	Inbound string `json:"inbound_default_policy"`
}

// ports makes a security group with the three open ports when the one that new servers of this project get keeps
// anybody out. Scaleway itself lets everybody in, so mostly there is nothing to do.
func (s *scaleway) ports(ctx context.Context, w wish) (string, error) {
	path := scalewayPath(w.Place, "security_groups")
	groups, err := scalewayList[scalewayGroup](ctx, s, path, url.Values{"project": {s.project}}, "security_groups")
	if err != nil {
		return "", err
	}
	closed := false
	for _, g := range groups {
		if !g.Default {
			continue
		}
		had, err := scalewayList[struct {
			Direction, Action string
			Editable          bool // false for the rules against mail, which every group has
		}](ctx, s, path+"/"+g.ID+"/rules", nil, "rules")
		if err != nil {
			return "", err
		}
		closed = g.Inbound == "drop"
		for _, r := range had {
			closed = closed || r.Editable && r.Direction == "inbound" && r.Action == "drop"
		}
	}
	if !closed {
		return "", nil
	}
	var made struct {
		Group scalewayGroup `json:"security_group"`
	}
	if err := s.do(ctx, "POST", path, nil, map[string]any{"name": w.Mark, "project": s.project, "tags": []string{w.Mark}, "stateful": true,
		"inbound_default_policy": "drop", "outbound_default_policy": "accept"}, &made); err != nil {
		return "", err
	}
	var rules []map[string]any
	for n, port := range []int{22, 80, 443} {
		rules = append(rules, map[string]any{"action": "accept", "direction": "inbound", "protocol": "TCP", "ip_range": "0.0.0.0/0", "dest_port_from": port, "position": n + 1})
	}
	path += "/" + made.Group.ID
	if err := s.do(ctx, "PUT", path+"/rules", nil, map[string]any{"rules": rules}, nil); err != nil {
		_ = s.do(ctx, "DELETE", path, nil, nil, nil)
		return "", err
	}
	return made.Group.ID, nil
}

// find also returns a disk or an address that has lost its server, as a machine without the company's ID: look says that
// it is gone, and remove deletes what is left.
func (s *scaleway) find(ctx context.Context, mark string) ([]machine, error) {
	found := make([][]machine, len(scalewayZones))
	errs := s.everywhere(func(n int, zone string) error {
		all, err := s.marked(ctx, zone, mark)
		for _, v := range all {
			found[n] = append(found[n], v.machine(zone, mark))
		}
		if err != nil || len(all) > 0 {
			return err
		}
		left, err := s.left(ctx, zone, mark, "")
		if len(left) > 0 {
			found[n] = []machine{scalewayServer{}.machine(zone, mark)}
		}
		return err
	})
	for _, err := range errs {
		if err != nil {
			return nil, err
		}
	}
	return slices.Concat(found...), nil
}

// marked returns the servers of one zone that carry the mark.
func (s *scaleway) marked(ctx context.Context, zone, mark string) ([]scalewayServer, error) {
	all, err := scalewayList[scalewayServer](ctx, s, scalewayPath(zone, "servers"), url.Values{"project": {s.project}, "tags": {mark}}, "servers")
	return slices.DeleteFunc(all, func(v scalewayServer) bool { return !slices.Contains(v.Tags, mark) }), err
}

// left returns the paths of what costs money without the server: its address and its disk, which carries the mark as its
// name. A disk that cannot be deleted yet is "".
func (s *scaleway) left(ctx context.Context, zone, mark, disk string) (paths []string, err error) {
	ips, err := scalewayList[struct {
		ID   string
		Tags []string
	}](ctx, s, scalewayPath(zone, "ips"), url.Values{"project": {s.project}, "tags": {mark}}, "ips")
	if err != nil {
		return nil, err
	}
	for _, ip := range ips {
		if slices.Contains(ip.Tags, mark) {
			paths = append(paths, scalewayPath(zone, "ips/"+ip.ID))
		}
	}
	disks, err := scalewayList[scalewayDisk](ctx, s, scalewayDisks(zone), url.Values{"project_id": {s.project}, "include_deleted": {"false"}}, "volumes")
	for _, d := range disks {
		switch {
		case d.Name != mark && d.ID != disk, d.Status == "deleted":
		case d.Status == "available", d.Status == "error":
			paths = append(paths, scalewayDisks(zone)+"/"+d.ID)
		default:
			paths = append(paths, "")
		}
	}
	return paths, err
}

// claim gives a disk the mark as its name, unless the order did: the documentation does not promise that. A disk that
// has lost its server is found by nothing else.
func (s *scaleway) claim(ctx context.Context, zone, mark, disk string) error {
	if disk == "" {
		return nil
	}
	var d scalewayDisk
	path := scalewayDisks(zone) + "/" + disk
	if err := s.do(ctx, "GET", path, nil, nil, &d); err != nil || d.Name == mark {
		return scalewayGone(err)
	}
	return scalewayGone(s.do(ctx, "PATCH", path, nil, map[string]any{"name": mark}, nil))
}

func (s *scaleway) server(ctx context.Context, zone, id string) (scalewayServer, error) {
	if id == "" {
		return scalewayServer{}, errGone
	}
	v, err := scalewayGet[scalewayServer](ctx, s, scalewayPath(zone, "servers/"+id), nil, "server")
	if refused(err).Status == http.StatusNotFound {
		err = errGone
	}
	if err == nil && v.Project != "" && !strings.EqualFold(v.Project, s.project) {
		// Its disk and its address would be looked for in the wrong project, and be forgotten.
		err = core.Conflict("other_project", core.T("This server is in another project at Scaleway than the one this key was connected with. Enter the ID of that project.", "Bu sunucu Scaleway’de bu anahtarla bağlanan projede değil, başka bir projede. O projenin kimliğini girin."))
	}
	return v, err
}

func scalewayID(id string) (zone, server, mark string) {
	zone, rest, _ := strings.Cut(id, "/")
	server, mark, _ = strings.Cut(rest, "/")
	return zone, server, mark
}

func (s *scaleway) look(ctx context.Context, id string) (machine, error) {
	zone, server, mark := scalewayID(id)
	v, err := s.server(ctx, zone, server)
	if err != nil {
		return machine{}, err
	}
	return v.machine(zone, mark), nil
}

// remove deletes the server and then its address, its disk and its security group. "terminate" is for a server that runs;
// it keeps the address and every disk of the kind we order. Local disks it would delete, and those only a person adds: as
// long as there are any, nothing is deleted.
func (s *scaleway) remove(ctx context.Context, id string) error {
	zone, server, mark := scalewayID(id)
	// What was just let go may be busy for a moment. A refusal ends the removal only when it stays.
	patience := 20
	busy := func(err error) error {
		if n := refused(err).Status; patience > 0 && (n == http.StatusBadRequest || n == http.StatusConflict || n == http.StatusPreconditionFailed) {
			patience--
			return nil
		}
		return scalewayGone(err)
	}
	var disk, asked string
	if err := until(ctx, func() (bool, error) {
		v, err := s.server(ctx, zone, server)
		if err == errGone {
			return true, nil
		}
		if err != nil || v.State == asked {
			return false, err
		}
		if local := v.local(); len(local) > 0 && (v.State == "running" || v.State == "stopped" || v.State == "stopped in place") {
			return false, core.Conflict("server_has_disks", core.Tf("Local disks are attached to this server at Scaleway: %s. Scaleway would delete them together with the server, so nothing was deleted. Switch the server off there and detach the disks you want to keep, delete the others and try again.",
				"Scaleway'de bu sunucuya bağlı yerel diskler var: %s. Scaleway bunları sunucuyla birlikte silerdi, bu yüzden hiçbir şey silinmedi. Sunucuyu orada kapatıp saklamak istediğiniz disklerin bağlantısını kesin, diğerlerini silin ve yeniden deneyin.", strings.Join(local, ", ")))
		}
		if now := v.Volumes["0"].ID; now != "" { // the last answers may not name it any more
			disk = now
		}
		if err := s.claim(ctx, zone, mark, disk); err != nil {
			return false, busy(err)
		}
		path := scalewayPath(zone, "servers/"+server)
		switch v.State {
		case "stopped":
			err = s.do(ctx, "DELETE", path, nil, nil, nil)
		case "running", "stopped in place":
			err = s.do(ctx, "POST", path+"/action", nil, map[string]any{"action": "terminate"}, nil)
		}
		if err == nil {
			asked = v.State
		}
		return false, busy(err)
	}); err != nil {
		return err
	}
	return until(ctx, func() (bool, error) {
		paths, err := s.left(ctx, zone, mark, disk)
		if err == nil && len(paths) == 0 {
			paths, err = s.groups(ctx, zone, mark)
		}
		if err != nil {
			return false, err
		}
		for _, path := range paths {
			if path == "" {
				continue
			}
			if err := busy(s.do(ctx, "DELETE", path, nil, nil, nil)); err != nil {
				return false, err
			}
		}
		return len(paths) == 0, nil
	})
}

// groups returns the paths of the security groups that ports made. They cost nothing.
func (s *scaleway) groups(ctx context.Context, zone, mark string) (paths []string, err error) {
	all, err := scalewayList[scalewayGroup](ctx, s, scalewayPath(zone, "security_groups"), url.Values{"project": {s.project}, "tags": {mark}}, "security_groups")
	for _, g := range all {
		if slices.Contains(g.Tags, mark) {
			paths = append(paths, scalewayPath(zone, "security_groups/"+g.ID))
		}
	}
	return paths, err
}

// scalewayGone forgives that something is gone already.
func scalewayGone(err error) error {
	if refused(err).Status == http.StatusNotFound {
		return nil
	}
	return err
}
