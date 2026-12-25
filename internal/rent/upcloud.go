package rent

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/lazyre"
)

// Built from https://developers.upcloud.com/1.3/ and the OpenAPI description at https://developers.upcloud.com/api/.

const (
	upcloudLabel = "gocker" // the key of the label that holds the mark
	upcloudHours = 672      // UpCloud bills by the hour, but never more than 28 days of a month
	upcloudPage  = 100      // the most it lists at once; without a number it is 25
)

var upcloudKind = &kind{
	ID:   "upcloud",
	Name: "UpCloud",
	Base: "https://api.upcloud.com",
	Make: "https://hub.upcloud.com/account/api-tokens",
	Net:  true,
	Fields: []Field{{
		ID: "token", Secret: true,
		Label: core.T("API token", "API anahtarı"),
		Help:  core.T("It begins with ucat_ and is shown only once.", "ucat_ ile başlar ve yalnızca bir kez gösterilir."),
	}},
	Steps: []core.Text{
		core.T("Sign in to the UpCloud Control Panel and open Account > API tokens. If you use workspaces, open Workspace settings > API tokens of the workspace that should pay for the servers.", "UpCloud Control Panel'de oturum açın ve Account > API tokens sayfasına gidin. Çalışma alanı kullanıyorsanız, sunucuların ücretini ödeyecek çalışma alanında Workspace settings > API tokens sayfasını açın."),
		core.T("Click Add new API token and give it a name, such as Gocker.", "Add new API token düğmesine tıklayın ve Gocker gibi bir ad verin."),
		core.T("Expiration: choose the longest time, 365 days. Afterwards Gocker needs a new token, also to delete servers.", "Expiration: en uzun süreyi, 365 günü seçin. Sonrasında Gocker'ın sunucu silmek için de yeni bir anahtara ihtiyacı olur."),
		core.T("Leave Allow token to create tokens off.", "Allow token to create tokens seçeneğini kapalı bırakın."),
		core.T("Allowed IP ranges: enter the public address of the machine Gocker runs on. If that address changes from time to time, check Allow access from all IP addresses instead.", "Allowed IP ranges: Gocker'ın çalıştığı makinenin genel adresini girin. Bu adres zaman zaman değişiyorsa bunun yerine Allow access from all IP addresses kutusunu işaretleyin."),
		core.T("Click Create API token and copy it right away.", "Create API token düğmesine tıklayın ve anahtarı hemen kopyalayın."),
	},
	Note: core.T("UpCloud takes the money from the balance of your account, which you fill up beforehand. When the balance is used up it shuts the servers down, and a month later it deletes them. In the free trial it deletes them when the trial ends, unless you have paid something in by then. The token can do everything your account there can do. Traffic costs nothing extra, but UpCloud may slow it down when you use far more than the plan includes. Backups you turn on there cost extra. Backups, and disks you attach there yourself, stay there when the server is deleted, and go on costing money.", "UpCloud ücreti, önceden yüklediğiniz hesap bakiyesinden düşer. Bakiye bittiğinde sunucuları kapatır, bir ay sonra da siler. Ücretsiz denemede, o zamana kadar ödeme yapmadıysanız deneme bitince sunucuları siler. Anahtar, oradaki hesabınızın yapabildiği her şeyi yapabilir. Trafik için ek ücret yoktur, ancak plana dahil olandan çok fazlasını kullanırsanız UpCloud hızı düşürebilir. Orada açtığınız yedekler ek ücretlidir. Yedekler ve orada kendiniz bağladığınız diskler sunucu silindiğinde orada kalır ve ücretlendirilmeye devam eder."),
	open: func(k key, base string, c *http.Client) (company, error) {
		return &upcloud{wire{name: "UpCloud", base: base + "/1.3", http: c, sign: bearer(strings.TrimSpace(k["token"])), words: upcloudWords, means: upcloudMeans}}, nil
	},
}

type upcloud struct{ wire }

// upcloudWords reads a refusal. The guide and the OpenAPI description name the two fields differently.
func upcloudWords(_ int, body []byte) (code, said string) {
	var a struct {
		Error struct {
			ErrorCode    string `json:"error_code"`
			ErrorMessage string `json:"error_message"`
			Code         string `json:"code"`
			Message      string `json:"message"`
		} `json:"error"`
	}
	_ = json.Unmarshal(body, &a)
	return cmp.Or(a.Error.ErrorCode, a.Error.Code), cmp.Or(a.Error.ErrorMessage, a.Error.Message)
}

func upcloudMeans(status int, code, said string) *core.Error {
	switch {
	case code == "SERVER_CREATING_LIMIT_REACHED":
		return errRefused("UpCloud", said) // too many at this moment, not too many in the account
	case strings.HasSuffix(code, "_LIMIT_REACHED"):
		return errLimit("UpCloud")
	case strings.HasSuffix(code, "_RESOURCES_UNAVAILABLE"):
		return errSoldOut("UpCloud")
	case status == http.StatusPaymentRequired, code == "TRIAL_PERIOD_OVER":
		return core.Conflict("account_payment", core.T("The balance of your UpCloud account is not enough. Add money there and try again.", "UpCloud hesabınızdaki bakiye yetersiz. Oradan bakiye yükleyip yeniden deneyin."))
	case status == http.StatusForbidden && said != "" && !strings.HasSuffix(code, "FORBIDDEN"):
		return errRefused("UpCloud", said) // it says 403 for much that has nothing to do with rights
	}
	return nil
}

// upcloudThing is a server or a storage.
type upcloudThing struct {
	UUID      string        `json:"uuid"`
	Title     string        `json:"title"`
	Type      string        `json:"type"`
	State     string        `json:"state"`
	Access    string        `json:"access"`
	Template  string        `json:"template_type"`
	Labels    upcloudLabels `json:"labels"`
	Addresses struct {
		List []struct {
			Access  string `json:"access"`
			Family  string `json:"family"`
			Address string `json:"address"`
		} `json:"ip_address"`
	} `json:"ip_addresses"`
	Devices struct {
		List []upcloudDevice `json:"storage_device"`
	} `json:"storage_devices"`
}

// upcloudDevice is a disk or CD-ROM at a server.
type upcloudDevice struct {
	Address string        `json:"address"`
	Storage string        `json:"storage"` // "" = an empty CD-ROM drive
	Plan    string        `json:"part_of_plan"`
	Labels  upcloudLabels `json:"labels"`
}

type upcloudPair struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

// upcloudLabels is a list at a storage, and an object around that list at a server.
type upcloudLabels []upcloudPair

func (l *upcloudLabels) UnmarshalJSON(raw []byte) error {
	var around struct {
		Label []upcloudPair `json:"label"`
	}
	if err := json.Unmarshal(raw, &around); err == nil {
		*l = around.Label
		return nil
	}
	return json.Unmarshal(raw, (*[]upcloudPair)(l))
}

func (l upcloudLabels) hold(mark string) bool {
	return slices.ContainsFunc(l, func(p upcloudPair) bool { return strings.EqualFold(p.Key, upcloudLabel) && p.Value == mark })
}

// list returns everything at path, or only what carries the mark. It goes on until a page brings nothing new, so that
// neither a smaller page nor an ignored offset cuts it short or keeps it going.
func (u *upcloud) list(ctx context.Context, path, mark string) (out []upcloudThing, err error) {
	seen := map[string]bool{}
	for {
		q := url.Values{"limit": {strconv.Itoa(upcloudPage)}, "offset": {strconv.Itoa(len(seen))}}
		if mark != "" {
			q.Set("label", upcloudLabel+"="+mark)
		}
		var page struct {
			Servers struct {
				Server []upcloudThing `json:"server"`
			} `json:"servers"`
			Storages struct {
				Storage []upcloudThing `json:"storage"`
			} `json:"storages"`
		}
		if err := u.do(ctx, http.MethodGet, path, q, nil, &page); err != nil {
			return nil, err
		}
		had := len(seen)
		for _, x := range append(page.Servers.Server, page.Storages.Storage...) {
			if seen[x.UUID] {
				continue
			}
			seen[x.UUID] = true
			if mark == "" || x.Labels.hold(mark) {
				out = append(out, x)
			}
		}
		if len(seen) == had {
			return out, nil
		}
	}
}

func (u *upcloud) check(ctx context.Context) error {
	return u.do(ctx, http.MethodGet, "/account", nil, nil, nil)
}

type upcloudPlan struct {
	Name   string `json:"name"`
	Cores  int    `json:"core_number"`
	Memory int64  `json:"memory_amount"` // MiB
	Disk   int64  `json:"storage_size"`  // GiB
	Tier   string `json:"storage_tier"`
	GPUs   int    `json:"gpu_amount"`
	Now    string `json:"current_offering"`
}

// plans returns the plans with a disk and an address, whose price is the whole price. That leaves out the Cloud Native
// plans, which have neither, those for graphics cards, and those that are no longer on sale.
func (u *upcloud) plans(ctx context.Context) ([]upcloudPlan, error) {
	var a struct {
		Plans struct {
			Plan []upcloudPlan `json:"plan"`
		} `json:"plans"`
	}
	if err := u.do(ctx, http.MethodGet, "/plan", nil, nil, &a); err != nil {
		return nil, err
	}
	return slices.DeleteFunc(a.Plans.Plan, func(p upcloudPlan) bool { return p.GPUs > 0 || p.Disk == 0 || p.Now == "no" }), nil
}

// The bracket holds a code name such as "(Noble Numbat)". Anything else there, such as "(with NVIDIA drivers & CUDA)",
// is a system for special work.
var upcloudTitle = lazyre.New(`^(Ubuntu|Debian)(?: Server| GNU/Linux)? (\d+(?:\.\d+)*)(?: LTS)?(?: \([A-Z][a-z]+(?: [A-Z][a-z]+)?\))?$`)

// systems returns the UUID of the template for each of our systems. Only templates with cloud-init run the script the
// way we need it.
func (u *upcloud) systems(ctx context.Context) (map[string]string, error) {
	all, err := u.list(ctx, "/storage/template", "")
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, x := range all {
		if m := upcloudTitle.FindStringSubmatch(x.Title); m != nil && x.Access == "public" && x.Template == "cloud-init" {
			if id := systemID(m[1], m[2]); id != "" {
				out[id] = x.UUID
			}
		}
	}
	return out, nil
}

func (u *upcloud) offers(ctx context.Context) (o Offers, err error) {
	var zones struct {
		Zones struct {
			Zone []struct {
				ID     string `json:"id"`
				Name   string `json:"description"`
				Public string `json:"public"`
			} `json:"zone"`
		} `json:"zones"`
	}
	if err := u.do(ctx, http.MethodGet, "/zone", nil, nil, &zones); err != nil {
		return o, err
	}
	places := map[string]bool{}
	for _, z := range zones.Zones.Zone {
		if z.Public != "yes" {
			continue // the private cloud of one customer
		}
		country, _, _ := strings.Cut(z.ID, "-")
		if country = strings.ToUpper(country); country == "UK" {
			country = "GB"
		}
		if len(country) != 2 {
			country = ""
		}
		places[z.ID] = true
		o.Places = append(o.Places, Place{ID: z.ID, Name: cmp.Or(z.Name, z.ID), Country: country})
	}
	plans, err := u.plans(ctx)
	if err != nil {
		return o, err
	}
	prices, currency, err := u.prices(ctx)
	if err != nil {
		return o, err
	}
	o.Currency = currency
	for _, p := range plans {
		s := Size{ID: p.Name, Name: p.Name, Cores: p.Cores, Memory: p.Memory << 20, Disk: p.Disk * gb, Arch: "amd64", Prices: map[string]Price{}}
		for zone, of := range prices {
			if cents := of[p.Name]; cents > 0 && places[zone] {
				s.Prices[zone] = Price{Month: strconv.FormatFloat(cents*upcloudHours/100, 'f', 2, 64), Hour: strconv.FormatFloat(cents/100, 'f', 6, 64)}
			}
		}
		o.Sizes = append(o.Sizes, s)
	}
	systems, err := u.systems(ctx)
	for id := range systems {
		o.Systems = append(o.Systems, System{ID: id, Name: systemName(id)})
	}
	return o, err
}

// prices returns what an hour of each plan costs in each zone, in hundredths of the currency of the account.
func (u *upcloud) prices(ctx context.Context) (out map[string]map[string]float64, currency string, err error) {
	var a struct {
		Prices struct {
			Currency string                       `json:"currency"`
			Zone     []map[string]json.RawMessage `json:"zone"`
		} `json:"prices"`
	}
	if err := u.do(ctx, http.MethodGet, "/price", nil, nil, &a); err != nil {
		return nil, "", err
	}
	out = map[string]map[string]float64{}
	for _, z := range a.Prices.Zone {
		var zone string
		if json.Unmarshal(z["name"], &zone) != nil {
			continue
		}
		out[zone] = map[string]float64{}
		for what, raw := range z {
			var p struct{ Amount, Price float64 }
			if plan, ok := strings.CutPrefix(what, "server_plan_"); ok && json.Unmarshal(raw, &p) == nil && p.Amount > 0 {
				out[zone][plan] = p.Price / p.Amount
			}
		}
	}
	if a.Prices.Currency != "" {
		return out, a.Prices.Currency, nil
	}
	// The guide shows a price list without a currency and says that it stands in the account.
	var me struct {
		Account struct{ Username, Currency string } `json:"account"`
	}
	if err := u.do(ctx, http.MethodGet, "/account", nil, nil, &me); err != nil {
		return nil, "", err
	}
	err = u.do(ctx, http.MethodGet, "/account/details/"+url.PathEscape(me.Account.Username), nil, nil, &me)
	return out, me.Account.Currency, err
}

func (u *upcloud) create(ctx context.Context, w wish) (machine, error) {
	plans, err := u.plans(ctx)
	if err != nil {
		return machine{}, err
	}
	systems, err := u.systems(ctx)
	if err != nil {
		return machine{}, err
	}
	at := slices.IndexFunc(plans, func(p upcloudPlan) bool { return p.Name == w.Size })
	if at < 0 || systems[w.System] == "" {
		return machine{}, errSoldOut(u.name)
	}
	plan := plans[at]
	type m = map[string]any
	labels := []upcloudPair{{upcloudLabel, w.Mark}}
	public := func(kind string) m {
		return m{"type": kind, "ip_addresses": m{"ip_address": []m{{"family": "IPv4"}}}}
	}
	in := m{"server": m{
		"zone": w.Place, "title": w.Name, "hostname": w.Name, "plan": plan.Name,
		"labels": m{"label": labels},
		// Without metadata cloud-init learns neither the key nor the script.
		"metadata":  "yes",
		"user_data": w.Script,
		"login_user": m{
			"username": "root", "create_password": "no", "ssh_keys": m{"ssh_key": []string{w.Key}},
		},
		// Switched on, it would hold back answers to the server's own DNS questions, because it knows no connections.
		"firewall": "off",
		// Otherwise the account may turn on backups by itself, which cost extra.
		"simple_backup": "no",
		"networking":    m{"interfaces": m{"interface": []m{public("public"), public("utility")}}},
		"storage_devices": m{"storage_device": []m{{
			"action": "clone", "storage": systems[w.System], "title": w.Name, "size": plan.Disk, "tier": plan.Tier, "labels": labels,
		}}},
	}}
	var out struct {
		Server upcloudThing `json:"server"`
	}
	if err := u.do(ctx, http.MethodPost, "/server", nil, in, &out); err != nil {
		if r := refused(err); r.Code != "" && r.Status < 500 {
			_ = u.sweep(ctx, w.Mark) // no server comes any more that could need the disk
		}
		return machine{}, err
	}
	if out.Server.UUID == "" {
		return machine{}, errAway(u.name)
	}
	return out.Server.machine(w.Mark), nil
}

// machine gives the server an ID that holds the mark too: with it remove finds the disk when the server is gone already.
func (x upcloudThing) machine(mark string) machine {
	m := machine{ID: x.UUID + "." + mark, Running: x.State == "started"}
	for _, a := range x.Addresses.List {
		if a.Access == "public" && a.Family == "IPv4" {
			m.Address = a.Address
			break
		}
	}
	return m
}

func (u *upcloud) find(ctx context.Context, mark string) (out []machine, err error) {
	all, err := u.list(ctx, "/server", mark)
	for _, x := range all {
		out = append(out, x.machine(mark))
	}
	return out, err
}

func (u *upcloud) look(ctx context.Context, id string) (machine, error) {
	uuid, mark, _ := strings.Cut(id, ".")
	x, err := u.server(ctx, uuid)
	if err != nil {
		return machine{}, err
	}
	return x.machine(mark), nil
}

func (u *upcloud) server(ctx context.Context, uuid string) (upcloudThing, error) {
	var a struct {
		Server upcloudThing `json:"server"`
	}
	err := u.do(ctx, http.MethodGet, "/server/"+url.PathEscape(uuid), nil, nil, &a)
	if refused(err).Code == "SERVER_NOT_FOUND" { // the 404 of something in between proves nothing
		err = errGone
	}
	a.Server.UUID = uuid
	return a.Server, err
}

// upcloudLater tells whether a refusal only means that the server or disk is busy or gone, which the next look shows.
func upcloudLater(err error) bool {
	code := refused(err).Code
	return strings.HasSuffix(code, "_NOT_FOUND") || strings.HasSuffix(code, "_STATE_ILLEGAL") || code == "DEVICE_ADDRESS_NOT_IN_USE"
}

func (u *upcloud) remove(ctx context.Context, id string) error {
	uuid, mark, _ := strings.Cut(id, ".")
	path := "/server/" + url.PathEscape(uuid)
	type m = map[string]any
	err := until(ctx, func() (bool, error) {
		x, err := u.server(ctx, uuid)
		if errors.Is(err, errGone) {
			return true, nil
		}
		if err != nil {
			return false, err
		}
		// UpCloud deletes every disk together with the server, so one that somebody attached there comes off first. A
		// disk of the plan without the mark is ours: it is there when the server was set up again.
		other := slices.IndexFunc(x.Devices.List, func(d upcloudDevice) bool {
			return d.Storage != "" && d.Plan != "yes" && !d.Labels.hold(mark)
		})
		switch {
		case x.State == "started":
			err = u.do(ctx, http.MethodPost, path+"/stop", nil, m{"stop_server": m{"stop_type": "hard"}}, nil)
		case x.State == "stopped" && other >= 0:
			err = u.do(ctx, http.MethodPost, path+"/storage/detach", nil, m{"storage_device": m{"address": x.Devices.List[other].Address}}, nil)
		case x.State == "stopped":
			err = u.do(ctx, http.MethodDelete, path, url.Values{"storages": {"1"}, "backups": {"keep"}}, nil, nil)
		}
		if upcloudLater(err) {
			err = nil
		}
		return false, err
	})
	if err != nil || mark == "" {
		return err
	}
	return u.sweep(ctx, mark)
}

// sweep deletes disks with the mark that no server holds any more. Backups are never ours, even if they should carry the
// labels of their disk: the order turns them off, so a person wanted them.
func (u *upcloud) sweep(ctx context.Context, mark string) error {
	return until(ctx, func() (bool, error) {
		left, err := u.list(ctx, "/storage/private", mark)
		if err != nil {
			return false, err
		}
		left = slices.DeleteFunc(left, func(x upcloudThing) bool { return x.Type == "backup" })
		for _, x := range left {
			err := u.do(ctx, http.MethodDelete, "/storage/"+url.PathEscape(x.UUID), url.Values{"backups": {"keep"}}, nil, nil)
			if err != nil && !upcloudLater(err) {
				return false, err
			}
		}
		return len(left) == 0, nil
	})
}
