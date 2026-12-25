package rent

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"slices"
	"strings"
	"sync"

	"github.com/boracomet/gocker/internal/core"
)

// vultr is built from https://docs.vultr.com, the published description of the API, and what the parts of it that need
// no key answer (regions, plans, os).
var vultr = &kind{
	ID: "vultr", Name: "Vultr",
	Fields: []Field{{ID: "token", Label: core.T("API key", "API anahtarı"), Secret: true,
		Help: core.T("Vultr shows it once, right after you made it.", "Vultr bunu yalnızca bir kez, oluşturduğunuz anda gösterir.")}},
	Make: "https://console.vultr.com/",
	Steps: []core.Text{
		core.T("Sign in to the Vultr Console. Click your user name at the top, then “Manage User”, then “API Access” in the menu on the left.",
			"Vultr Console'da oturum açın. Üstte kullanıcı adınıza, sonra “Manage User”, ardından soldaki menüde “API Access” seçeneğine tıklayın."),
		core.T("Open the organization marked “Current”. If there is a button “Enable API Access”, click it: it makes your first key. Otherwise click “Create API Key”, type a name such as Gocker, and click “Generate API Key”.",
			"“Current” olarak işaretli organizasyonu açın. “Enable API Access” düğmesi varsa ona tıklayın: ilk anahtarınızı oluşturur. Yoksa “Create API Key” düğmesine tıklayın, Gocker gibi bir ad yazın ve “Generate API Key” düğmesine tıklayın."),
		core.T("Copy the key right away and paste it here. Then tick “I have successfully copied the key.” there and click “Finalize Key Generation”.",
			"Anahtarı hemen kopyalayıp buraya yapıştırın. Sonra orada “I have successfully copied the key.” kutusunu işaretleyin ve “Finalize Key Generation” düğmesine tıklayın."),
		core.T("Look at “Access Control List” on the same page: Vultr answers a key only from the addresses that are allowed there. This is the most common reason why a new key does not work. Click “Add IP to Allowlist” and enter the public address of the machine Gocker runs on. If that address changes from time to time, leave “Any IPv4” and “Any IPv6” switched on.",
			"Aynı sayfada “Access Control List” bölümüne bakın: Vultr bir anahtara yalnızca orada izin verilen adreslerden yanıt verir. Yeni bir anahtarın çalışmamasının en sık nedeni budur. “Add IP to Allowlist” düğmesine tıklayın ve Gocker'ın çalıştığı makinenin genel adresini girin. Bu adres zaman zaman değişiyorsa “Any IPv4” ve “Any IPv6” seçeneklerini açık bırakın."),
		core.T("The key may do everything its user may. If you want it to do less, click the name of the organization, “Manage Organization”, “Users”, “Add User”, choose “Service User”, give it only the right to deploy and manage servers, and make the key there.",
			"Anahtar, kullanıcısının yapabildiği her şeyi yapabilir. Daha azını yapmasını istiyorsanız organizasyonun adına, “Manage Organization”, “Users”, “Add User” seçeneklerine tıklayın, “Service User” seçin, ona yalnızca sunucu açma ve yönetme izni verin ve anahtarı orada oluşturun."),
	},
	Note: core.T("Vultr bills every started hour, but never more than the price of a month. A server that is switched off costs the same. Traffic beyond the included amount costs extra. Snapshots, volumes and reserved addresses that you add at Vultr yourself stay there when the server is deleted, and go on costing money.",
		"Vultr başlayan her saati ücretlendirir, ama hiçbir zaman bir aylık fiyattan fazlasını almaz. Kapalı bir sunucu da aynı ücrete tabidir. Dahil olan miktarı aşan trafik ayrıca ücretlidir. Vultr'da kendi eklediğiniz anlık görüntüler (snapshot), diskler (volume) ve ayrılmış adresler sunucu silindiğinde orada kalır ve ücretlendirilmeye devam eder."),
	Net:  true,
	Base: "https://api.vultr.com/v2",
	open: func(k key, base string, c *http.Client) (company, error) {
		return vultrAPI{&wire{name: "Vultr", base: base, http: c, sign: bearer(strings.TrimSpace(k["token"])), words: vultrWords, means: vultrMeans}}, nil
	},
}

type vultrAPI struct{ *wire }

func vultrWords(_ int, body []byte) (code, said string) {
	var a struct{ Error string }
	_ = json.Unmarshal(body, &a) // what is no JSON has no words
	return "", a.Error
}

// vultrMeans goes by the words, because Vultr has no codes. It publishes no list of them either: what it does not know
// reaches people as Vultr wrote it.
func vultrMeans(status int, _, said string) *core.Error {
	said = strings.ToLower(said)
	has := func(words ...string) bool {
		return slices.ContainsFunc(words, func(w string) bool { return strings.Contains(said, w) })
	}
	switch {
	case status == http.StatusUnauthorized:
		return core.Bad("key", "bad_key", core.T("Vultr does not accept this key. Copy it again, and look under “API Access” at Vultr whether the “Access Control List” allows the address of this machine.",
			"Vultr bu anahtarı kabul etmiyor. Yeniden kopyalayın ve Vultr'da “API Access” altındaki “Access Control List” bölümünün bu makinenin adresine izin verip vermediğine bakın."))
	case status == http.StatusTooManyRequests:
	case has("add funds", "additional credit", "payment method", "credit card"):
		return errUnpaid("Vultr")
	case has("unavailable", "not available") && has("plan", "region", "location"):
		return errSoldOut("Vultr")
	case has("limit") && has("maximum", "reached", "exceed"):
		return errLimit("Vultr")
	}
	return nil
}

// vultrList reads all pages of a list.
func vultrList[T any](ctx context.Context, v vultrAPI, name string) (all []T, err error) {
	q := url.Values{"per_page": {"500"}}
	if name == "plans" {
		q.Set("type", "all")
	}
	for {
		var page map[string]json.RawMessage
		if err := v.do(ctx, "GET", "/"+name, q, nil, &page); err != nil {
			return nil, err
		}
		var some []T
		var meta struct{ Links struct{ Next string } }
		if err := errors.Join(json.Unmarshal(page[strings.ReplaceAll(name, "-", "_")], &some), json.Unmarshal(page["meta"], &meta)); err != nil {
			return nil, errAway(v.name).With(err)
		}
		all = append(all, some...)
		if meta.Links.Next == "" {
			return all, nil
		}
		q.Set("cursor", meta.Links.Next)
	}
}

func (v vultrAPI) check(ctx context.Context) error {
	if err := v.do(ctx, "GET", "/instances", url.Values{"per_page": {"1"}}, nil, nil); err != nil {
		return err
	}
	var a struct{ Account struct{ Acls []string } }
	if err := v.do(ctx, "GET", "/account", nil, nil, &a); err != nil {
		if refused(err).Status == http.StatusForbidden {
			return nil // it may not look at the account, which says nothing about servers
		}
		return err
	}
	// A user whose rights come from policies alone may have an empty list.
	if acls := a.Account.Acls; len(acls) > 0 && !slices.Contains(acls, "provisioning") && !slices.Contains(acls, "manage_users") {
		return errRights(v.name)
	}
	return nil
}

type vultrPrice struct {
	Month json.Number `json:"monthly_cost"`
	Hour  json.Number `json:"hourly_cost"`
}

type vultrPlan struct {
	ID    string
	Type  string
	Cores int   `json:"vcpu_count"`
	RAM   int64 // MB
	Disk  int64 // GB
	vultrPrice
	Local map[string]vultrPrice `json:"location_cost"` // of the places where it costs something else
}

// fits tells whether an app belongs there: on Cloud Compute with its High Performance and High Frequency kinds, and on
// Optimized Cloud Compute. That leaves out graphics cards, the plans with extra large disks (voc-s), those with IPv6
// only, and VX1, which starts from a separate volume with a price of its own that the list does not show.
func (p vultrPlan) fits() bool {
	return slices.Contains([]string{"vc2", "vhp", "vhf", "voc"}, p.Type) && !strings.HasPrefix(p.ID, "voc-s-") && !strings.HasSuffix(p.ID, "-v6") && p.Month != ""
}

type vultrOS struct {
	ID                 int
	Name, Arch, Family string
}

// system is our name for it. Vultr calls it "Ubuntu 24.04 LTS x64" or "Debian 13 x64 (trixie)".
func (o vultrOS) system() string {
	if words := strings.Fields(o.Name); len(words) > 1 && o.Arch == "x64" {
		return systemID(o.Family, words[1])
	}
	return ""
}

func (v vultrAPI) offers(ctx context.Context) (Offers, error) {
	o := Offers{Currency: "USD"}
	regions, err := vultrList[struct{ ID, City, Country string }](ctx, v, "regions")
	if err != nil {
		return o, err
	}
	plans, err := vultrList[vultrPlan](ctx, v, "plans")
	if err != nil {
		return o, err
	}
	systems, err := vultrList[vultrOS](ctx, v, "os")
	if err != nil {
		return o, err
	}
	for _, s := range systems {
		if id := s.system(); id != "" {
			o.Systems = append(o.Systems, System{ID: id, Name: systemName(id)})
		}
	}
	// A plan also names places where it is sold out, so every place is asked. Vultr allows 30 requests a second.
	free, errs := make([][]string, len(regions)), make([]error, len(regions))
	var wg sync.WaitGroup
	gate := make(chan struct{}, 4)
	for i, r := range regions {
		o.Places = append(o.Places, Place{ID: r.ID, Name: r.City, Country: r.Country})
		wg.Go(func() {
			gate <- struct{}{}
			defer func() { <-gate }()
			var a struct {
				Plans []string `json:"available_plans"`
			}
			errs[i] = v.do(ctx, "GET", "/regions/"+url.PathEscape(r.ID)+"/availability", nil, nil, &a)
			free[i] = a.Plans
		})
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return o, err
		}
	}
	for _, p := range plans {
		if !p.fits() {
			continue
		}
		// Vultr has no plans with arm64.
		s := Size{ID: p.ID, Name: p.ID, Cores: p.Cores, Memory: p.RAM << 20, Disk: p.Disk * gb, Arch: "amd64", Own: p.Type == "voc", Prices: map[string]Price{}}
		for i, r := range regions {
			if !slices.Contains(free[i], p.ID) {
				continue
			}
			price := p.vultrPrice
			if here, ok := p.Local[r.ID]; ok {
				price = here
			}
			s.Prices[r.ID] = Price{Month: price.Month.String(), Hour: price.Hour.String()}
		}
		o.Sizes = append(o.Sizes, s)
	}
	return o, nil
}

// vultrPorts opens the firewall inside the system: Vultr's Ubuntu and Debian come with ufw switched on. Outside the
// server nothing is closed, because it belongs to no firewall group.
const vultrPorts = `#!/bin/sh
command -v ufw >/dev/null || exit 0
for port in 22 80 443; do ufw allow "$port/tcp"; done
`

// vultrFirst packs both scripts for cloud-init, which runs them one after the other as root.
func vultrFirst(scripts ...string) (string, error) {
	var b bytes.Buffer
	w := multipart.NewWriter(&b)
	fmt.Fprintf(&b, "Content-Type: multipart/mixed; boundary=%q\r\nMIME-Version: 1.0\r\n\r\n", w.Boundary())
	for i, s := range scripts {
		part, err := w.CreatePart(textproto.MIMEHeader{
			"Content-Type":              {`text/x-shellscript; charset="utf-8"`},
			"Content-Transfer-Encoding": {"base64"},
			"Content-Disposition":       {fmt.Sprintf(`attachment; filename="part-%03d"`, i+1)},
		})
		if err != nil {
			return "", err
		}
		for line := range slices.Chunk([]byte(base64.StdEncoding.EncodeToString([]byte(s))), 76) {
			fmt.Fprintf(part, "%s\r\n", line)
		}
	}
	if err := w.Close(); err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(b.Bytes()), nil
}

func (v vultrAPI) create(ctx context.Context, w wish) (machine, error) {
	systems, err := vultrList[vultrOS](ctx, v, "os")
	if err != nil {
		return machine{}, err
	}
	at := slices.IndexFunc(systems, func(s vultrOS) bool { return s.system() == w.System })
	if at < 0 {
		return machine{}, core.Conflict("system_gone", core.Tf("Vultr no longer offers %s. Choose another system.", "Vultr artık %s sunmuyor. Başka bir sistem seçin.", systemName(w.System)))
	}
	first, err := vultrFirst(vultrPorts, w.Script)
	if err != nil {
		return machine{}, err
	}
	var k struct {
		Key struct{ ID string } `json:"ssh_key"`
	}
	if err := v.do(ctx, "POST", "/ssh-keys", nil, map[string]string{"name": w.Mark, "ssh_key": w.Key}, &k); err != nil {
		return machine{}, err
	}
	var a struct{ Instance vultrServer }
	err = v.do(ctx, "POST", "/instances", nil, map[string]any{
		"region": w.Place, "plan": w.Size, "os_id": systems[at].ID, "label": w.Name, "hostname": w.Name, "tags": []string{w.Mark},
		"sshkey_id": []string{k.Key.ID}, "user_data": first, "backups": "disabled", "activation_email": false,
	}, &a)
	if err != nil {
		// After a clear no there is no server that needs the key. Otherwise it goes with the server.
		if s := refused(err).Status; s >= 400 && s < 500 {
			_ = v.dropKeys(context.WithoutCancel(ctx), w.Mark) // costs nothing if it stays
		}
		return machine{}, err
	}
	return a.Instance.machine(w.Mark), nil
}

type vultrServer struct {
	ID      string
	Address string `json:"main_ip"`
	Status  string
	Power   string `json:"power_status"`
	Tags    []string
}

// machine puts the mark into the ID, so that remove knows the SSH key even when the server is gone already.
func (s vultrServer) machine(mark string) machine {
	m := machine{ID: s.ID + "/" + mark, Address: s.Address, Running: s.Status == "active" && s.Power == "running"}
	if m.Address == "0.0.0.0" { // not chosen yet
		m.Address = ""
	}
	return m
}

func (v vultrAPI) find(ctx context.Context, mark string) (out []machine, err error) {
	all, err := vultrList[vultrServer](ctx, v, "instances")
	for _, s := range all {
		if slices.Contains(s.Tags, mark) {
			out = append(out, s.machine(mark))
		}
	}
	return out, err
}

func (v vultrAPI) look(ctx context.Context, id string) (machine, error) {
	server, mark, _ := strings.Cut(id, "/")
	var a struct{ Instance vultrServer }
	err := v.do(ctx, "GET", "/instances/"+url.PathEscape(server), nil, nil, &a)
	if refused(err).Status == http.StatusNotFound {
		return machine{}, errGone
	}
	if err != nil {
		return machine{}, err
	}
	return a.Instance.machine(mark), nil
}

// remove needs to delete only the server: its disk and its address are part of it, and automatic backups, which create
// leaves off, cost a share of its price. The SSH key costs nothing, but nobody needs it any more.
func (v vultrAPI) remove(ctx context.Context, id string) error {
	server, mark, _ := strings.Cut(id, "/")
	no := v.do(ctx, "DELETE", "/instances/"+url.PathEscape(server), nil, nil, nil)
	err := until(ctx, func() (bool, error) {
		_, err := v.look(ctx, id)
		if errors.Is(err, errGone) {
			return true, nil
		}
		return false, errors.Join(no, err)
	})
	if err != nil {
		return err
	}
	return v.dropKeys(ctx, mark)
}

// dropKeys deletes the SSH keys of an order. There are several when create had to be repeated.
func (v vultrAPI) dropKeys(ctx context.Context, mark string) error {
	all, err := vultrList[struct{ ID, Name string }](ctx, v, "ssh-keys")
	for _, k := range all {
		if k.Name != mark || mark == "" {
			continue
		}
		if e := v.do(ctx, "DELETE", "/ssh-keys/"+url.PathEscape(k.ID), nil, nil, nil); e != nil && refused(e).Status != http.StatusNotFound {
			err = errors.Join(err, e)
		}
	}
	return err
}
