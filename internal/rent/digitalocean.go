package rent

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/boracomet/gocker/internal/core"
	"golang.org/x/crypto/ssh"
)

var digitalOcean = &kind{
	ID: "digitalocean", Name: "DigitalOcean", Net: true,
	Base: "https://api.digitalocean.com/v2",
	Make: "https://cloud.digitalocean.com/account/api/tokens",
	Fields: []Field{{
		ID: "token", Label: core.T("Access token", "Erişim anahtarı"), Secret: true,
		Help: core.T("DigitalOcean calls it a personal access token. It begins with dop_v1_.", "DigitalOcean buna personal access token diyor. dop_v1_ ile başlar."),
	}},
	Steps: []core.Text{
		core.T("Sign in at DigitalOcean, open Account and then API in the menu, and press Generate New Token.", "DigitalOcean'da oturum açın, menüden önce Account, sonra API sayfasını açın ve Generate New Token düğmesine basın."),
		core.T("Type a name, such as Gocker. Under Expiration choose how long the token works. After that day Gocker can neither open nor delete servers there until you give it a new one.", "Gocker gibi bir ad yazın. Expiration altında anahtarın ne kadar süre çalışacağını seçin. O günden sonra siz yeni bir anahtar verene kadar Gocker orada sunucu açamaz ve silemez."),
		core.T("Under Scopes choose Custom Scopes. Tick create, read and delete for droplet, and create and read for ssh_key and tag.", "Scopes altında Custom Scopes seçeneğini seçin. droplet için create, read ve delete; ssh_key ve tag için create ve read kutularını işaretleyin."),
		core.T("Tick read and delete for block_storage, block_storage_snapshot, image, snapshot and reserved_ip. Gocker needs them so that nothing that costs money stays behind when you delete a server.", "block_storage, block_storage_snapshot, image, snapshot ve reserved_ip için read ve delete kutularını işaretleyin. Bir sunucuyu sildiğinizde geride ücretli bir şey kalmaması için Gocker'ın bunlara ihtiyacı var."),
		core.T("When DigitalOcean says that a choice needs others, tick those too: update for block_storage, and read for actions, regions, sizes and vpc.", "DigitalOcean bir seçimin başkalarını da gerektirdiğini söylerse onları da işaretleyin: block_storage için update; actions, regions, sizes ve vpc için read."),
		core.T("Press Generate Token and copy the token. DigitalOcean shows it only once.", "Generate Token düğmesine basın ve anahtarı kopyalayın. DigitalOcean onu yalnızca bir kez gösterir."),
	},
	Note: core.T("A server that is only switched off costs the same. Traffic beyond what your servers include costs extra. When you delete a server here, its volumes, snapshots and reserved IPs at DigitalOcean are deleted too. Backups that you switched on there cost extra, and DigitalOcean keeps them until the day it shows next to them.", "Yalnızca kapatılmış bir sunucu da aynı ücrete tabidir. Sunucularınıza dahil olandan fazla trafik ayrıca ücretlidir. Bir sunucuyu buradan sildiğinizde DigitalOcean'daki volume, snapshot ve reserved IP'leri de silinir. Orada açtığınız yedekler ayrıca ücretlidir ve DigitalOcean onları yanlarında gösterdiği güne kadar saklar."),
	open: func(k key, base string, c *http.Client) (company, error) {
		put := bearer(strings.TrimSpace(k["token"]))
		return &ocean{wire{name: "DigitalOcean", base: base, http: c, words: oceanWords, means: oceanMeans, sign: func(r *http.Request, body []byte) error {
			if strings.HasSuffix(r.URL.Path, "/dangerous") {
				r.Header.Set("X-Dangerous", "true")
			}
			return put(r, body)
		}}}, nil
	},
}

type ocean struct{ wire }

func oceanWords(_ int, body []byte) (code, said string) {
	var a struct{ ID, Message string }
	_ = json.Unmarshal(body, &a)
	return a.ID, a.Message
}

// oceanMeans goes by the words, because a reached limit has the same status and the same code as a missing right.
func oceanMeans(status int, _, said string) *core.Error {
	said = strings.ToLower(said)
	has := func(s string) bool { return strings.Contains(said, s) }
	switch {
	case status == http.StatusUnauthorized || status >= 500:
	case has("droplet limit"):
		return errLimit("DigitalOcean")
	case has("payment method"):
		return errUnpaid("DigitalOcean")
	case has("capacity"), has("size") && (has("not available") || has("unavailable") || has("disabled")):
		return errSoldOut("DigitalOcean")
	}
	return nil
}

func missing(err error) bool { return refused(err).Status == http.StatusNotFound }

// check reads one of everything remove has to see, and then asks for a server, a tag and an SSH key without any of the
// fields they need. DigitalOcean cannot make anything of that, but it says when the token may not even ask. The last
// question needs every right to delete that remove needs. It only repeats a deletion that failed before, and no server
// has that number.
func (o *ocean) check(ctx context.Context) error {
	for _, path := range []string{"/droplets", "/tags", "/account/keys", "/volumes", "/snapshots", "/reserved_ips"} {
		if err := o.do(ctx, "GET", path, url.Values{"per_page": {"1"}}, nil, nil); err != nil {
			return err
		}
	}
	for _, path := range []string{"/tags", "/account/keys", "/droplets", "/droplets/2147483647/destroy_with_associated_resources/retry"} {
		err := o.do(ctx, "POST", path, nil, struct{}{}, nil)
		var told *core.Error
		if errors.As(err, &told) && (told.Code == "bad_key" || told.Code == "key_rights" || told.Code == "company_away") {
			return err
		}
	}
	return nil
}

// oceanList reads a list to its last page.
func oceanList[T any](ctx context.Context, o *ocean, path, field string, q url.Values) (all []T, err error) {
	if q == nil {
		q = url.Values{}
	}
	q.Set("per_page", "200")
	for page := 1; ; page++ {
		q.Set("page", strconv.Itoa(page))
		var a map[string]json.RawMessage
		if err := o.do(ctx, "GET", path, q, nil, &a); err != nil {
			return nil, err
		}
		var part []T
		if err := json.Unmarshal(a[field], &part); err != nil {
			return nil, errAway(o.name).With(err)
		}
		all = append(all, part...)
		var links struct{ Pages struct{ Next string } }
		if raw := a["links"]; raw != nil {
			if err := json.Unmarshal(raw, &links); err != nil {
				return nil, errAway(o.name).With(err)
			}
		}
		if links.Pages.Next == "" || len(part) == 0 {
			return all, nil
		}
	}
}

// The API names a place "New York 3" and tells no country.
var oceanCountries = map[string]string{
	"nyc": "US", "sfo": "US", "atl": "US", "ric": "US", "mkc": "US", "mem": "US",
	"ams": "NL", "fra": "DE", "lon": "GB", "tor": "CA", "sgp": "SG", "blr": "IN", "syd": "AU",
}

func (o *ocean) offers(ctx context.Context) (Offers, error) {
	out := Offers{Currency: "USD"}
	regions, err := oceanList[struct {
		Slug, Name string
		Available  bool
		Sizes      []string
	}](ctx, o, "/regions", "regions", nil)
	if err != nil {
		return out, err
	}
	sizes, err := oceanList[oceanSize](ctx, o, "/sizes", "sizes", nil)
	if err != nil {
		return out, err
	}
	images, err := oceanList[struct{ Slug string }](ctx, o, "/images", "images", url.Values{"type": {"distribution"}})
	if err != nil {
		return out, err
	}
	for _, r := range regions {
		out.Places = append(out.Places, Place{ID: r.Slug, Name: r.Name, Country: oceanCountries[strings.TrimRight(r.Slug, "0123456789")]})
	}
	for _, s := range sizes {
		if !s.fits() {
			continue
		}
		price := Price{Month: strconv.FormatFloat(s.PriceMonthly, 'f', 2, 64), Hour: strconv.FormatFloat(s.PriceHourly, 'f', 5, 64)}
		size := Size{ID: s.Slug, Name: s.Slug, Cores: s.VCPUs, Memory: s.Memory << 20, Disk: s.Disk * gb, Arch: "amd64", Own: !strings.HasPrefix(s.Slug, "s-"), Prices: map[string]Price{}}
		for _, r := range regions {
			// Both lists have to agree: each of them alone is known to name what cannot be ordered.
			if r.Available && slices.Contains(r.Sizes, s.Slug) && slices.Contains(s.Regions, r.Slug) {
				size.Prices[r.Slug] = price
			}
		}
		out.Sizes = append(out.Sizes, size)
	}
	for _, i := range images {
		version, ok := strings.CutPrefix(strings.TrimSuffix(i.Slug, "-x64"), "ubuntu-")
		id := systemID("ubuntu", strings.ReplaceAll(version, "-", "."))
		// DigitalOcean promises only for Ubuntu that the script for the first start runs, not for Debian.
		if ok && id != "" && oceanImage(id) == i.Slug {
			out.Systems = append(out.Systems, System{ID: id, Name: systemName(id)})
		}
	}
	return out, nil
}

// oceanImage turns "ubuntu-24.04" into "ubuntu-24-04-x64".
func oceanImage(system string) string { return strings.ReplaceAll(system, ".", "-") + "-x64" }

type oceanSize struct {
	Slug, Description string
	Memory            int64 // MB
	VCPUs             int
	Disk              int64   // GB
	PriceMonthly      float64 `json:"price_monthly"`
	PriceHourly       float64 `json:"price_hourly"`
	Regions           []string
	Available         bool
	DiskInfo          []struct{ Type string } `json:"disk_info"`
	GPUInfo           json.RawMessage         `json:"gpu_info"`
}

// fits leaves out graphics cards, the families for special work (Memory-Optimized and Storage-Optimized) and old ones,
// and the v5 sizes: their address is an item of its own on the bill, and the API does not tell its price. They are the
// ones that start from a separate disk.
func (s oceanSize) fits() bool {
	about := strings.ToLower(s.Description)
	for _, word := range []string{"gpu", "memory", "storage", "legacy"} {
		if strings.Contains(about, word) {
			return false
		}
	}
	for _, d := range s.DiskInfo {
		if d.Type == "boot" {
			return false
		}
	}
	graphics := len(s.GPUInfo) > 0 && string(s.GPUInfo) != "null" || strings.HasPrefix(s.Slug, "gpu-")
	v5 := strings.HasPrefix(s.Slug, "s5-") || strings.HasPrefix(s.Slug, "g5-")
	return s.Available && !graphics && !v5 && s.PriceMonthly > 0
}

type droplet struct {
	ID       int64
	Status   string
	Tags     []string
	Networks struct {
		V4 []struct {
			Address string `json:"ip_address"`
			Type    string
		}
	}
}

func (d droplet) machine() machine {
	m := machine{ID: strconv.FormatInt(d.ID, 10), Running: d.Status == "active"}
	for _, n := range d.Networks.V4 {
		if n.Type == "public" {
			m.Address = n.Address
			break
		}
	}
	return m
}

// create makes the tag before the server, so that a token that may not make tags is stopped while nothing costs money.
func (o *ocean) create(ctx context.Context, w wish) (machine, error) {
	key, err := o.key(ctx, w.Key)
	if err != nil {
		return machine{}, err
	}
	if err := o.do(ctx, "POST", "/tags", nil, map[string]string{"name": w.Mark}, nil); err != nil {
		// It is there already when an earlier try got this far.
		if o.do(ctx, "GET", "/tags/"+url.PathEscape(w.Mark), nil, nil, nil) != nil {
			return machine{}, err
		}
	}
	var a struct{ Droplet droplet }
	err = o.do(ctx, "POST", "/droplets", nil, map[string]any{
		"name": w.Name, "region": w.Place, "size": w.Size, "image": oceanImage(w.System),
		"ssh_keys": []int64{key}, "tags": []string{w.Mark}, "user_data": w.Script,
	}, &a)
	if err == nil && a.Droplet.ID == 0 {
		err = errAway(o.name)
	}
	if err != nil {
		return machine{}, err
	}
	return a.Droplet.machine(), nil
}

// key returns the ID of the panel's SSH key in the account. All servers share it, so it stays when one of them goes.
func (o *ocean) key(ctx context.Context, line string) (int64, error) {
	public, _, _, _, err := ssh.ParseAuthorizedKey([]byte(line))
	if err != nil {
		return 0, err
	}
	var a struct {
		Key struct{ ID int64 } `json:"ssh_key"`
	}
	known := func() error {
		return o.do(ctx, "GET", "/account/keys/"+ssh.FingerprintLegacyMD5(public), nil, nil, &a)
	}
	if err = known(); missing(err) {
		err = o.do(ctx, "POST", "/account/keys", nil, map[string]string{"name": "gocker", "public_key": line}, &a)
		// Another order may have added it in between.
		if err != nil && known() == nil {
			err = nil
		}
	}
	return a.Key.ID, err
}

func (o *ocean) find(ctx context.Context, mark string) ([]machine, error) {
	all, err := oceanList[droplet](ctx, o, "/droplets", "droplets", url.Values{"tag_name": {mark}})
	if missing(err) {
		return nil, nil
	}
	var out []machine
	for _, d := range all {
		if slices.Contains(d.Tags, mark) {
			out = append(out, d.machine())
		}
	}
	return out, err
}

func (o *ocean) look(ctx context.Context, id string) (machine, error) {
	var a struct{ Droplet droplet }
	err := o.do(ctx, "GET", "/droplets/"+url.PathEscape(id), nil, nil, &a)
	if missing(err) {
		return machine{}, errGone
	}
	if err == nil && a.Droplet.ID == 0 {
		err = errAway(o.name)
	}
	if err != nil {
		return machine{}, err
	}
	return a.Droplet.machine(), nil
}

// oceanEnd tells how far DigitalOcean is with deleting a server and what belongs to it.
type oceanEnd struct {
	Droplet     oceanLeft
	Resources   map[string][]oceanLeft
	CompletedAt string `json:"completed_at"`
	Failures    int
}

type oceanLeft struct {
	ID, Name string
	Error    string `json:"error_message"`
}

// left says what could not be deleted, "" when all of it went.
func (e oceanEnd) left() string {
	all := []oceanLeft{e.Droplet}
	for _, kind := range slices.Sorted(maps.Keys(e.Resources)) {
		all = append(all, e.Resources[kind]...)
	}
	for _, x := range all {
		if said := strings.TrimSpace(x.Error); said != "" {
			return x.Name + ": " + said
		}
	}
	if e.Failures > 0 {
		return strconv.Itoa(e.Failures) + " resources could not be destroyed"
	}
	return ""
}

// remove deletes the server together with its volumes, snapshots and reserved addresses. DigitalOcean does that by
// itself after one request and remembers what it could not delete, also when the server is gone: so the first question
// is whether an earlier try left something behind.
func (o *ocean) remove(ctx context.Context, id string) error {
	path := "/droplets/" + url.PathEscape(id) + "/destroy_with_associated_resources"
	var end oceanEnd
	err := o.do(ctx, "GET", path+"/status", nil, nil, &end)
	if err != nil && !missing(err) {
		return err
	}
	before := end.CompletedAt
	switch {
	case before != "" && end.left() != "":
		err = o.do(ctx, "POST", path+"/retry", nil, nil, nil)
		if refused(err).Status == http.StatusConflict { // it is at it already
			err = nil
		}
	case before == "" && end.Droplet.ID != "":
		err = nil
	default:
		if err = o.do(ctx, "DELETE", path+"/dangerous", nil, nil, nil); missing(err) {
			return nil
		}
	}
	if err != nil {
		return err
	}
	return until(ctx, func() (bool, error) {
		var end oceanEnd
		err := o.do(ctx, "GET", path+"/status", nil, nil, &end)
		left := end.left()
		switch {
		case missing(err): // the server goes last, so look below tells enough
		case err != nil:
			return false, err
		case end.CompletedAt == "", left != "" && end.CompletedAt == before:
			return false, nil
		case left != "":
			return false, errRefused(o.name, left)
		}
		_, err = o.look(ctx, id)
		if errors.Is(err, errGone) {
			return true, nil
		}
		return false, err
	})
}
