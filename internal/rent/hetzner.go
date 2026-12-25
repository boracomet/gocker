package rent

import (
	"context"
	"encoding/json"
	"maps"
	"math/big"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/boracomet/gocker/internal/core"
)

// hetzner is built from https://docs.hetzner.cloud/reference/cloud and the OpenAPI description behind it.
var hetzner = &kind{
	ID: "hetzner", Name: "Hetzner Cloud",
	Fields: []Field{{ID: "token", Label: core.T("API token", "API token"), Secret: true,
		Help: core.T("Hetzner shows it once, right after you made it.", "Hetzner bunu yalnızca bir kez, oluşturduğunuz anda gösterir.")}},
	Make: "https://console.hetzner.com/",
	Steps: []core.Text{
		core.T("Sign in to Hetzner Console and open a project. A new project just for this is best, because the token can change everything in its project and nothing outside it.",
			"Hetzner Console'da oturum açın ve bir proje açın. En iyisi yalnızca bunun için yeni bir projedir, çünkü token kendi projesindeki her şeyi değiştirebilir, dışındaki hiçbir şeyi değiştiremez."),
		core.T("Click “Security” in the menu on the left, then “API tokens” at the top, then “Generate API token”.",
			"Soldaki menüde “Security”, ardından üstte “API tokens”, sonra “Generate API token” düğmesine tıklayın."),
		core.T("Type a description, such as Gocker, and choose “Read & Write”. With “Read” no server can be opened.",
			"Gocker gibi bir açıklama yazın ve “Read & Write” seçin. “Read” ile sunucu açılamaz."),
		core.T("Copy the token right away and paste it here.", "Token'ı hemen kopyalayıp buraya yapıştırın."),
	},
	Note: core.T("Hetzner bills every started hour, but never more than the price of a month. Traffic beyond the included amount costs extra. When you delete a server here, its addresses, volumes, backups and snapshots at Hetzner are deleted with it.",
		"Hetzner başlayan her saati ücretlendirir, ama hiçbir zaman bir aylık fiyattan fazlasını almaz. Dahil olan miktarı aşan trafik ayrıca ücretlidir. Bir sunucuyu buradan sildiğinizde Hetzner'deki adresleri, diskleri (volume), yedekleri ve anlık görüntüleri (snapshot) de onunla birlikte silinir."),
	Net:  true,
	Base: "https://api.hetzner.cloud/v1",
	open: func(k key, base string, c *http.Client) (company, error) {
		return hetznerAPI{&wire{name: "Hetzner", base: base, http: c, sign: bearer(strings.TrimSpace(k["token"])), words: hetznerWords, means: hetznerMeans}}, nil
	},
}

const (
	hetznerMark  = "gocker"        // the label with the mark of the order
	hetznerOwner = "gocker-server" // the label remove puts on everything that has to go with a server: its ID
)

type hetznerAPI struct{ *wire }

func hetznerWords(_ int, body []byte) (code, said string) {
	var a struct {
		Error struct{ Code, Message string }
	}
	_ = json.Unmarshal(body, &a) // what is no JSON has no words
	return a.Error.Code, a.Error.Message
}

func hetznerMeans(_ int, code, _ string) *core.Error {
	switch code {
	case "resource_unavailable", "placement_error":
		return errSoldOut("Hetzner")
	case "resource_limit_exceeded":
		return errLimit("Hetzner")
	case "maintenance":
		return errAway("Hetzner")
	case "protected":
		return hetznerProtected()
	}
	return nil
}

func hetznerProtected() *core.Error {
	return core.Conflict("company_protected", core.T("The server, or something that belongs to it, is protected against deletion at Hetzner. Switch the protection off there and try again.",
		"Sunucu ya da ona ait bir şey Hetzner'de silinmeye karşı korunuyor. Korumayı orada kapatıp yeniden deneyin."))
}

// settle sends a request until nothing else is under way that keeps the company from doing it. What is gone needs no
// change any more.
func (h hetznerAPI) settle(ctx context.Context, method, path string, in, out any) error {
	return until(ctx, func() (bool, error) {
		err := h.do(ctx, method, path, nil, in, out)
		switch refused(err).Code {
		case "locked", "conflict", "must_be_unassigned":
			return false, nil
		case "not_found":
			return true, nil
		}
		return true, err
	})
}

// hetznerList reads all pages of a list. The answer calls the list as the path does.
func hetznerList[T any](ctx context.Context, h hetznerAPI, what string, q url.Values) (all []T, err error) {
	if q == nil {
		q = url.Values{}
	}
	q.Set("per_page", "50")
	for page := 1; ; {
		q.Set("page", strconv.Itoa(page))
		var a map[string]json.RawMessage
		if err := h.do(ctx, "GET", "/"+what, q, nil, &a); err != nil {
			return nil, err
		}
		var some []T
		var meta struct {
			Pagination struct {
				Next int `json:"next_page"`
			}
		}
		if err := json.Unmarshal(a[what], &some); err != nil {
			return nil, errAway(h.name).With(err)
		}
		if err := json.Unmarshal(a["meta"], &meta); err != nil {
			return nil, errAway(h.name).With(err)
		}
		all = append(all, some...)
		if meta.Pagination.Next <= page {
			return all, nil
		}
		page = meta.Pagination.Next
	}
}

// check asks for an SSH key without a name and without the key. Nothing can come of that, but a token that may only
// read is refused before anybody looks at what is missing.
func (h hetznerAPI) check(ctx context.Context) error {
	err := h.do(ctx, "POST", "/ssh_keys", nil, struct{}{}, nil)
	switch refused(err).Code {
	case "invalid_input", "json_error", "resource_limit_exceeded":
		return nil
	}
	return err
}

type hetznerPrice struct {
	Location string
	Hour     struct{ Net string } `json:"price_hourly"`
	Month    struct{ Net string } `json:"price_monthly"`
}

func (h hetznerAPI) offers(ctx context.Context) (o Offers, err error) {
	var prices struct {
		Pricing struct {
			Currency   string
			PrimaryIPs []struct {
				Type   string
				Prices []hetznerPrice
			} `json:"primary_ips"`
		}
	}
	if err := h.do(ctx, "GET", "/pricing", nil, nil, &prices); err != nil {
		return o, err
	}
	o.Currency = prices.Pricing.Currency
	address := map[string]hetznerPrice{} // of the IPv4 address, IPv6 is free
	for _, ip := range prices.Pricing.PrimaryIPs {
		for _, p := range ip.Prices {
			if ip.Type == "ipv4" {
				address[p.Location] = p
			}
		}
	}
	places, err := hetznerList[struct{ Name, City, Country string }](ctx, h, "locations", nil)
	if err != nil {
		return o, err
	}
	for _, p := range places {
		o.Places = append(o.Places, Place{ID: p.Name, Name: p.City, Country: p.Country})
	}
	sizes, err := hetznerList[struct {
		Name, Description string
		Cores             int
		Memory, Disk      float64
		CPU               string `json:"cpu_type"`
		Architecture      string
		Prices            []hetznerPrice
		Locations         []struct {
			Name        string
			Available   bool
			Deprecation *struct{}
		}
	}](ctx, h, "server_types", nil)
	if err != nil {
		return o, err
	}
	for _, t := range sizes {
		s := Size{ID: t.Name, Name: t.Description, Cores: t.Cores, Memory: int64(t.Memory * gb), Disk: int64(t.Disk * gb),
			Arch: hetznerArch[t.Architecture], Own: t.CPU == "dedicated", Prices: map[string]Price{}}
		// Left out where the company has announced the end of a size: those are its old families.
		free := map[string]bool{}
		for _, l := range t.Locations {
			free[l.Name] = l.Available && l.Deprecation == nil
		}
		for _, p := range t.Prices {
			ip := address[p.Location]
			if month := hetznerSum(p.Month.Net, ip.Month.Net); free[p.Location] && month != "" {
				s.Prices[p.Location] = Price{Month: month, Hour: hetznerSum(p.Hour.Net, ip.Hour.Net)}
			}
		}
		if s.Arch != "" {
			o.Sizes = append(o.Sizes, s)
		}
	}
	images, err := hetznerList[struct {
		Name, Architecture string
		Flavor             string `json:"os_flavor"`
		Version            string `json:"os_version"`
	}](ctx, h, "images", url.Values{"type": {"system"}, "status": {"available"}})
	if err != nil {
		return o, err
	}
	// The company picks the image for the processor by itself. So a system is only offered when both have it.
	arches := map[string]map[string]bool{}
	for _, i := range images {
		if id := systemID(i.Flavor, i.Version); id != "" && id == i.Name {
			if arches[id] == nil {
				arches[id] = map[string]bool{}
			}
			if arches[id][i.Architecture] = true; len(arches[id]) == len(hetznerArch) {
				o.Systems = append(o.Systems, System{ID: id, Name: systemName(id)})
			}
		}
	}
	return o, nil
}

var hetznerArch = map[string]string{"x86": "amd64", "arm": "arm64"}

// hetznerSum adds the price of a server and of its address. When one is missing there is no sum, because it would be
// too low.
func hetznerSum(server, address string) string {
	a, ok := new(big.Rat).SetString(server)
	b, too := new(big.Rat).SetString(address)
	if !ok || !too {
		return ""
	}
	whole, rest, _ := strings.Cut(a.Add(a, b).FloatString(10), ".")
	rest = strings.TrimRight(rest, "0")
	return whole + "." + rest + strings.Repeat("0", max(0, 2-len(rest)))
}

type hetznerServer struct {
	ID         int64
	Status     string
	Protection struct{ Delete bool }
	Net        struct {
		IPv4 *struct{ IP string }
	} `json:"public_net"`
}

func (s hetznerServer) machine() machine {
	m := machine{ID: strconv.FormatInt(s.ID, 10), Running: s.Status == "running"}
	if s.Net.IPv4 != nil {
		m.Address = s.Net.IPv4.IP
	}
	return m
}

// create needs no firewall: a server without one is open. Its name can be there only once in a project, so that the
// company itself refuses a second server for the same order.
func (h hetznerAPI) create(ctx context.Context, w wish) (machine, error) {
	k, err := h.sshKey(ctx, w)
	if err != nil {
		return machine{}, err
	}
	var a struct{ Server hetznerServer }
	err = h.do(ctx, "POST", "/servers", nil, map[string]any{
		"name": w.Name, "location": w.Place, "server_type": w.Size, "image": w.System,
		"ssh_keys": []int64{k}, "user_data": w.Script, "labels": map[string]string{hetznerMark: w.Mark},
		"public_net": map[string]bool{"enable_ipv4": true, "enable_ipv6": true}, "start_after_create": true,
	}, &a)
	if err != nil {
		return machine{}, err
	}
	return a.Server.machine(), nil
}

// sshKey returns the ID of the key in the project. The company takes each key only once, so all servers share it, and
// it stays there: it costs nothing. Without a key the company would make a password and mail it.
func (h hetznerAPI) sshKey(ctx context.Context, w wish) (int64, error) {
	type sshKey struct {
		ID     int64
		Public string `json:"public_key"`
	}
	same := func(a, b string) bool {
		x, y := strings.Fields(a), strings.Fields(b)
		return len(x) > 1 && len(y) > 1 && x[0] == y[0] && x[1] == y[1]
	}
	for again := false; ; again = true {
		all, err := hetznerList[sshKey](ctx, h, "ssh_keys", nil)
		if err != nil {
			return 0, err
		}
		for _, k := range all {
			if same(k.Public, w.Key) {
				return k.ID, nil
			}
		}
		var a struct {
			Key sshKey `json:"ssh_key"`
		}
		err = h.do(ctx, "POST", "/ssh_keys", nil, map[string]string{"name": w.Mark, "public_key": w.Key}, &a)
		if again || refused(err).Code != "uniqueness_error" { // else another order was faster
			return a.Key.ID, err
		}
	}
}

func (h hetznerAPI) find(ctx context.Context, mark string) (out []machine, err error) {
	all, err := hetznerList[hetznerServer](ctx, h, "servers", url.Values{"label_selector": {hetznerMark + "=" + mark}})
	for _, s := range all {
		out = append(out, s.machine())
	}
	return out, err
}

func (h hetznerAPI) server(ctx context.Context, id string) (hetznerServer, error) {
	var a struct{ Server hetznerServer }
	err := h.do(ctx, "GET", "/servers/"+url.PathEscape(id), nil, nil, &a)
	if refused(err).Status == http.StatusNotFound {
		err = errGone
	}
	return a.Server, err
}

func (h hetznerAPI) look(ctx context.Context, id string) (machine, error) {
	s, err := h.server(ctx, id)
	if err != nil {
		return machine{}, err
	}
	return s.machine(), nil
}

// hetznerThing is something that goes on costing money when its server is gone.
type hetznerThing struct {
	ID         int64
	Type       string
	Labels     map[string]string
	Protection struct{ Delete bool }
	From       *struct{ ID int64 } `json:"created_from"` // images
	Server     int64               // floating IPs
	Assignee   *struct {           // volumes
		ID   int64
		Type string
	}
	AssigneeID   int64  `json:"assignee_id"` // primary IPs
	AssigneeType string `json:"assignee_type"`
}

// at is the server it is attached to, 0 = none.
func (t hetznerThing) at() int64 {
	switch {
	case t.Assignee != nil && t.Assignee.Type == "server":
		return t.Assignee.ID
	case t.AssigneeType == "server":
		return t.AssigneeID
	}
	return t.Server
}

func (t hetznerThing) path(what string) string {
	return "/" + what + "/" + strconv.FormatInt(t.ID, 10)
}

var hetznerThings = []string{"primary_ips", "floating_ips", "volumes", "images"}

// remove deletes the server first. The company only detaches what else belongs to it, and then nobody could tell any
// more whose it was. So everything gets a label before, and a second try finds it after an interruption. Backups go
// with the server.
func (h hetznerAPI) remove(ctx context.Context, id string) error {
	s, err := h.server(ctx, id)
	if err == nil {
		err = h.removeServer(ctx, s, id)
	}
	if err != nil && err != errGone {
		return err
	}
	for _, what := range hetznerThings {
		if err := until(ctx, func() (bool, error) { return h.sweep(ctx, what, id) }); err != nil {
			return err
		}
	}
	return nil
}

func (h hetznerAPI) removeServer(ctx context.Context, s hetznerServer, id string) error {
	if s.Protection.Delete {
		return hetznerProtected()
	}
	mine := map[string][]hetznerThing{}
	for _, what := range hetznerThings {
		q := url.Values{}
		if what == "images" {
			q.Set("type", "snapshot")
		}
		all, err := hetznerList[hetznerThing](ctx, h, what, q)
		if err != nil {
			return err
		}
		for _, t := range all {
			if t.at() != s.ID && (t.Type != "snapshot" || t.From == nil || t.From.ID != s.ID) {
				continue
			}
			if t.Protection.Delete {
				return hetznerProtected()
			}
			mine[what] = append(mine[what], t)
		}
	}
	for what, things := range mine {
		for _, t := range things {
			labels := map[string]string{}
			maps.Copy(labels, t.Labels) // the company replaces them all
			labels[hetznerOwner] = id
			if err := h.settle(ctx, "PUT", t.path(what), map[string]any{"labels": labels}, nil); err != nil {
				return err
			}
		}
	}
	var a struct {
		Action struct {
			ID     int64
			Status string
			Error  *struct{ Message string }
		}
	}
	if err := h.settle(ctx, "DELETE", "/servers/"+id, nil, &a); err != nil {
		return err
	}
	return until(ctx, func() (bool, error) {
		switch a.Action.Status {
		case "running":
			a.Action.Status = ""
			return false, h.settle(ctx, "GET", "/actions/"+strconv.FormatInt(a.Action.ID, 10), nil, &a)
		case "error":
			said := ""
			if a.Action.Error != nil {
				said = a.Action.Error.Message
			}
			return false, errRefused(h.name, said)
		}
		return true, nil
	})
}

// sweep deletes what carries the label of a server that is gone, and tells whether nothing of it is left. What was
// attached to another server in the meantime belongs there now.
func (h hetznerAPI) sweep(ctx context.Context, what, id string) (bool, error) {
	left, err := hetznerList[hetznerThing](ctx, h, what, url.Values{"label_selector": {hetznerOwner + "=" + id}})
	if err != nil {
		return false, err
	}
	done := true
	for _, t := range left {
		switch strconv.FormatInt(t.at(), 10) {
		case "0":
			if err := h.settle(ctx, "DELETE", t.path(what), nil, nil); err != nil {
				return false, err
			}
		case id:
			done = false
		}
	}
	return done, nil
}
