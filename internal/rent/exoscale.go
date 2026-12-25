package rent

import (
	"context"
	"crypto/hmac"
	"crypto/md5"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math/big"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

const (
	exoscaleName = "Exoscale"
	exoscaleBase = "https://api-ch-gva-2.exoscale.com"
	exoscaleRule = "operation in ['get-organization', 'list-zones', 'list-instance-types', 'list-templates', 'list-quotas', 'get-operation', 'list-instances', 'get-instance', 'create-instance', 'delete-instance', 'list-security-groups', 'create-security-group', 'add-rule-to-security-group', 'delete-security-group', 'list-ssh-keys', 'register-ssh-key', 'delete-ssh-key']"
)

// exoscale is built from https://community.exoscale.com/reference/api/ and the OpenAPI description behind it. That API
// knows no prices: they come from the list behind https://www.exoscale.com/pricing.
var exoscale = &kind{
	ID: "exoscale", Name: exoscaleName,
	Fields: []Field{
		{ID: "key", Label: core.T("API key", "API key"), Help: core.T("It begins with EXO.", "EXO ile başlar."), Example: "EXO0123456789abcdef01234567"},
		{ID: "secret", Label: core.T("API secret", "API secret"), Secret: true,
			Help: core.T("Exoscale shows it once, right after you made the key.", "Exoscale bunu yalnızca bir kez, anahtarı oluşturduğunuz anda gösterir.")},
	},
	Make: "https://portal.exoscale.com",
	Steps: []core.Text{
		core.T("Sign in to the Exoscale portal, open “IAM”, then “Roles”, and add a new role. Give it a name such as Gocker.",
			"Exoscale portalında oturum açın, “IAM”, ardından “Roles” bölümünü açıp yeni bir rol ekleyin. Gocker gibi bir ad verin."),
		core.Tf("Set “Default service strategy” to “Deny”. Under “Service Classes” add “compute” and “iam”, and also “organization” if you see it in the list. Give each of them one rule with the action “allow” and this expression: %s",
			"“Default service strategy” seçeneğini “Deny” yapın. “Service Classes” altında “compute” ve “iam” ekleyin; listede görüyorsanız “organization” da ekleyin. Her birine “allow” eylemi ve şu ifadeyle birer kural verin: %s", exoscaleRule),
		core.T("Open “IAM”, then “Keys”, add a new API key and choose the role you just made.",
			"“IAM”, ardından “Keys” bölümünü açın, yeni bir API anahtarı ekleyin ve az önce oluşturduğunuz rolü seçin."),
		core.T("Copy the API key and the API secret right away and paste both here.", "API key ve API secret değerlerini hemen kopyalayıp ikisini de buraya yapıştırın."),
	},
	Note: core.T("Exoscale bills by use; the price of a month is that of 730 hours, with the disk and the address. A server that is only switched off still costs its disk. Outgoing traffic beyond 1.42 GB per server and hour costs extra. Elastic IPs and block storage volumes that you add at Exoscale yourself stay there when the server is deleted, and go on costing money. Snapshots would be deleted with it: as long as the server has any, Gocker does not delete it and tells you what to do.",
		"Exoscale kullanıma göre ücret alır; aylık fiyat, disk ve adres dahil 730 saatin fiyatıdır. Yalnızca kapatılan bir sunucunun diski ücretlendirilmeye devam eder. Sunucu başına saatte 1,42 GB'ı aşan giden trafik ayrıca ücretlidir. Exoscale'de kendiniz eklediğiniz Elastic IP adresleri ve block storage diskleri sunucu silindiğinde orada kalır ve ücretlendirilmeye devam eder. Anlık görüntüler (snapshot) ise onunla birlikte silinirdi: sunucuda bunlardan biri olduğu sürece Gocker sunucuyu silmez ve ne yapmanız gerektiğini söyler."),
	Net:  true,
	Base: exoscaleBase,
	open: func(k key, base string, c *http.Client) (company, error) {
		prices := "https://portal.exoscale.com"
		if base != exoscaleBase {
			prices = base
		}
		api := wire{name: exoscaleName, base: base + "/v2", http: c, sign: exoscaleSign(strings.TrimSpace(k["key"]), strings.TrimSpace(k["secret"])), words: exoscaleWords, means: exoscaleMeans}
		return &exoscaleAPI{wire: api, prices: wire{name: exoscaleName, base: prices, http: c}}, nil
	},
}

// exoscaleAPI asks the first zone about what is the same everywhere. Every zone has an address of its own for the rest.
type exoscaleAPI struct {
	wire
	prices wire
}

// exoscaleSign signs as https://openapi-v2.exoscale.com/topic/topic-api-request-signature says.
func exoscaleSign(key, secret string) func(*http.Request, []byte) error {
	return func(r *http.Request, body []byte) error {
		q := r.URL.Query()
		names, values := slices.Sorted(maps.Keys(q)), ""
		for _, n := range names {
			values += q.Get(n)
		}
		head := "EXO2-HMAC-SHA256 credential=" + key
		if len(names) > 0 {
			head += ",signed-query-args=" + strings.Join(names, ";")
		}
		expires := strconv.FormatInt(time.Now().Add(10*time.Minute).Unix(), 10)
		h := hmac.New(sha256.New, []byte(secret))
		h.Write([]byte(r.Method + " " + r.URL.EscapedPath() + "\n" + string(body) + "\n" + values + "\n\n" + expires))
		r.Header.Set("Authorization", head+",expires="+expires+",signature="+base64.StdEncoding.EncodeToString(h.Sum(nil)))
		return nil
	}
}

// exoscaleWords reads a refusal, which has only a message, and an operation that failed, which also has a reason.
func exoscaleWords(_ int, body []byte) (code, said string) {
	var a struct{ Reason, Message string }
	_ = json.Unmarshal(body, &a) // what is no JSON has no words
	return a.Reason, a.Message
}

// exoscaleMeans goes by the message, because the company has no codes. Only the first two are known word for word.
func exoscaleMeans(status int, _, words string) *core.Error {
	said := strings.ToLower(words)
	switch {
	case status == http.StatusForbidden && strings.Contains(said, "invalid key"):
		return errKey(exoscaleName)
	case status == http.StatusForbidden && strings.Contains(said, "has expired"):
		return core.Conflict("clock_wrong", core.T("Exoscale refuses requests from this machine because its clock is wrong. Set the clock and try again.", "Bu makinenin saati yanlış olduğu için Exoscale istekleri reddediyor. Saati düzeltip yeniden deneyin."))
	case status == http.StatusForbidden && strings.Contains(said, "policy"): // it names the service class that has no rule for this
		return core.Conflict("key_rights", core.Tf("The key for Exoscale may not do this. Give its role the rules that are shown where you connect the account. Exoscale says: %s", "Exoscale anahtarının buna izni yok. Rolüne, hesabı bağladığınız yerde gösterilen kuralları verin. Exoscale'in yanıtı: %s", words))
	case status < 400 || status == http.StatusTooManyRequests || status >= 500:
		return nil
	case strings.Contains(said, "suspended"):
		return errUnpaid(exoscaleName)
	case strings.Contains(said, "quota"):
		return errLimit(exoscaleName)
	}
	return nil
}

func (e *exoscaleAPI) check(ctx context.Context) error {
	if _, err := e.currency(ctx); err != nil {
		return err
	}
	for _, path := range []string{"/instance", "/security-group", "/ssh-key", "/quota"} {
		if err := e.do(ctx, "GET", path, nil, nil, nil); err != nil {
			return err
		}
	}
	return nil
}

func (e *exoscaleAPI) currency(ctx context.Context) (string, error) {
	var o struct{ Currency string }
	err := e.do(ctx, "GET", "/organization", nil, nil, &o)
	return strings.ToUpper(o.Currency), err
}

type exoscaleZone struct {
	Name     string
	Endpoint string `json:"api-endpoint"`
}

func (e *exoscaleAPI) zones(ctx context.Context) ([]exoscaleZone, error) {
	var a struct{ Zones []exoscaleZone }
	err := e.do(ctx, "GET", "/zone", nil, nil, &a)
	return a.Zones, err
}

func (e *exoscaleAPI) in(z exoscaleZone) *wire {
	w := e.wire
	w.base = strings.TrimSuffix(z.Endpoint, "/")
	return &w
}

func (e *exoscaleAPI) zone(ctx context.Context, name string) (*wire, error) {
	all, err := e.zones(ctx)
	if err != nil {
		return nil, err
	}
	for _, z := range all {
		if z.Name == name && z.Endpoint != "" {
			return e.in(z), nil
		}
	}
	return nil, errRefused(exoscaleName, "no zone "+name)
}

// exoscaleCities are from https://www.exoscale.com/datacenters/, by the middle of the name of a zone.
var exoscaleCities = map[string]string{"gva": "Geneva", "dk": "Zurich", "vie": "Vienna", "fra": "Frankfurt", "muc": "Munich", "sof": "Sofia", "zag": "Zagreb", "mad": "Madrid"}

func (e *exoscaleAPI) offers(ctx context.Context) (Offers, error) {
	var o Offers
	var err error
	if o.Currency, err = e.currency(ctx); err != nil {
		return o, err
	}
	zones, err := e.zones(ctx)
	if err != nil {
		return o, err
	}
	for _, z := range zones {
		p := Place{ID: z.Name, Name: z.Name}
		if part := strings.Split(z.Name, "-"); len(part) == 3 && len(part[0]) == 2 {
			p.Country = strings.ToUpper(part[0])
			if city := exoscaleCities[part[1]]; city != "" {
				p.Name = city + " (" + z.Name + ")" // Vienna has two
			}
		}
		o.Places = append(o.Places, p)
	}
	systems, err := exoscaleSystems(ctx, &e.wire)
	if err != nil {
		return o, err
	}
	for id := range systems {
		o.Systems = append(o.Systems, System{ID: id, Name: systemName(id)})
	}
	var lists map[string]map[string]string // currency, what for, price of an hour
	if err := e.prices.do(ctx, "GET", "/api/pricing/opencompute", nil, nil, &lists); err != nil {
		return o, err
	}
	var a struct {
		Types []struct {
			ID, Size, Family string
			Cpus, Gpus       int
			Memory           int64
			Zones            []string
			Authorized       bool
		} `json:"instance-types"`
	}
	if err := e.do(ctx, "GET", "/instance-type", nil, nil, &a); err != nil {
		return o, err
	}
	for _, t := range a.Types {
		// The other families have graphics cards, or belong to disks of at least a terabyte. What is not authorized has to
		// be asked for in a ticket first.
		if !t.Authorized || t.Gpus > 0 || !slices.Contains([]string{"standard", "cpu", "memory"}, t.Family) {
			continue
		}
		// The disk is ours to choose, from 10 GiB: 50, or as much as there is memory.
		disk := max(50, t.Memory/gb)
		price, ok := exoscalePrice(lists[strings.ToLower(o.Currency)], t.Family, t.Size, disk)
		if !ok {
			continue
		}
		s := Size{ID: t.ID + "/" + strconv.FormatInt(disk, 10), Name: t.Family + "." + t.Size, Cores: t.Cpus, Memory: t.Memory, Disk: disk * gb, Arch: "amd64", Prices: map[string]Price{}}
		for _, z := range zones {
			if slices.Contains(t.Zones, z.Name) {
				s.Prices[z.Name] = price
			}
		}
		o.Sizes = append(o.Sizes, s)
	}
	return o, nil
}

// exoscalePrice adds the disk, which is billed apart, to an hour of a server. Its public address is free.
func exoscalePrice(list map[string]string, family, size string, disk int64) (Price, bool) {
	name := "running_"
	if family != "standard" {
		name += family + "_"
	}
	server, ok := new(big.Rat).SetString(list[name+strings.ReplaceAll(size, "-", "_")])
	volume, okay := new(big.Rat).SetString(list["volume"])
	if !ok || !okay || server.Sign() <= 0 || volume.Sign() <= 0 {
		return Price{}, false
	}
	hour := server.Add(server, volume.Mul(volume, big.NewRat(disk, 1)))
	text := strings.TrimRight(hour.FloatString(8), "0")
	return Price{Month: new(big.Rat).Mul(hour, big.NewRat(730, 1)).FloatString(2), Hour: strings.TrimSuffix(text, ".")}, true
}

// exoscaleSystems returns the newest template of the company for every system, by our name for it.
func exoscaleSystems(ctx context.Context, w *wire) (map[string]string, error) {
	type template struct {
		ID, Family, Version, Maintainer string
		Created                         time.Time `json:"created-at"`
	}
	var a struct{ Templates []template }
	if err := w.do(ctx, "GET", "/template", url.Values{"visibility": {"public"}}, nil, &a); err != nil {
		return nil, err
	}
	slices.SortFunc(a.Templates, func(a, b template) int { return a.Created.Compare(b.Created) })
	out := map[string]string{}
	for _, t := range a.Templates {
		if id := systemID(t.Family, t.Version); id != "" && t.Maintainer == exoscaleName {
			out[id] = t.ID
		}
	}
	return out, nil
}

type exoscaleRef struct {
	ID string `json:"id"`
}

// exoscaleOperation is the answer to everything that changes something: it goes on there after the answer.
type exoscaleOperation struct {
	ID        string      `json:"id"`
	State     string      `json:"state"`
	Reason    string      `json:"reason"`
	Message   string      `json:"message"`
	Reference exoscaleRef `json:"reference"`
}

// ended says whether an operation is over, and gives the refusal when it failed.
func (o exoscaleOperation) ended(w *wire) (bool, error) {
	switch o.State {
	case "pending":
		return false, nil
	case "success":
		return true, nil
	}
	raw, _ := json.Marshal(o)
	return true, w.no(http.StatusConflict, raw)
}

// change sends a request and waits until what it started is done. It returns the ID of what was changed.
func (e *exoscaleAPI) change(ctx context.Context, w *wire, method, path string, in any) (string, error) {
	var o exoscaleOperation
	if err := w.do(ctx, method, path, nil, in, &o); err != nil {
		return "", err
	}
	err := until(ctx, func() (bool, error) {
		if over, err := o.ended(w); over {
			return true, err
		}
		return false, w.do(ctx, "GET", "/operation/"+o.ID, nil, nil, &o)
	})
	return o.Reference.ID, err
}

const exoscaleLabel = "gocker" // the label with the mark of the order

// create gives the server a security group and an SSH key of its own. Both are free and have the mark as their name.
func (e *exoscaleAPI) create(ctx context.Context, w wish) (machine, error) {
	z, err := e.zone(ctx, w.Place)
	if err != nil {
		return machine{}, err
	}
	systems, err := exoscaleSystems(ctx, z)
	if err != nil {
		return machine{}, err
	}
	size, text, _ := strings.Cut(w.Size, "/")
	disk, err := strconv.Atoi(text)
	if err != nil || systems[w.System] == "" {
		return machine{}, errRefused(exoscaleName, "no "+w.System+" or no size "+w.Size)
	}
	group, name, err := e.ready(ctx, z, w)
	if err != nil {
		e.undo(ctx, z, w.Mark)
		return machine{}, err
	}
	var o exoscaleOperation
	err = z.do(ctx, "POST", "/instance", nil, map[string]any{
		"name": w.Name, "labels": map[string]string{exoscaleLabel: w.Mark}, "instance-type": exoscaleRef{size}, "disk-size": disk,
		"template": exoscaleRef{systems[w.System]}, "public-ip-assignment": "inet4", "security-groups": []exoscaleRef{{group}},
		"ssh-keys": []map[string]string{{"name": name}}, "user-data": base64.StdEncoding.EncodeToString([]byte(w.Script)),
	}, &o)
	if err != nil {
		if s := refused(err).Status; s >= 400 && s < 500 { // after any other error the server may be on its way, and needs both
			e.undo(ctx, z, w.Mark)
		}
		return machine{}, e.why(ctx, z, err)
	}
	if o.Reference.ID == "" {
		return machine{}, errAway(exoscaleName)
	}
	m := machine{ID: w.Place + "/" + o.Reference.ID + "/" + w.Mark}
	// A company that has no room says so in the operation, a moment after it took the order.
	for range 5 {
		if o.State == "timeout" { // nobody knows yet whether there is a server: look finds out
			break
		}
		over, err := o.ended(z)
		if err != nil {
			err = e.why(ctx, z, err)
			if e.remove(ctx, m.ID) == nil {
				m = machine{}
			}
			return m, err
		}
		if over || z.do(ctx, "GET", "/operation/"+o.ID, nil, nil, &o) != nil {
			break
		}
		select {
		case <-ctx.Done():
			return m, nil
		case <-time.After(pause):
		}
	}
	return m, nil
}

// ready makes what a server needs before it exists, and returns the ID of its security group and the name of its key.
func (e *exoscaleAPI) ready(ctx context.Context, z *wire, w wish) (group, name string, err error) {
	if err := e.sweep(ctx, z, w.Mark); err != nil { // an earlier try with this mark may have left them
		return "", "", err
	}
	group, err = e.change(ctx, z, "POST", "/security-group", map[string]string{"name": w.Mark})
	if err != nil {
		return "", "", err
	}
	for _, port := range []int{22, 80, 443} {
		rule := map[string]any{"flow-direction": "ingress", "protocol": "tcp", "network": "0.0.0.0/0", "start-port": port, "end-port": port}
		if _, err := e.change(ctx, z, "POST", "/security-group/"+group+"/rules", rule); err != nil {
			return "", "", err
		}
	}
	_, err = e.change(ctx, z, "POST", "/ssh-key", map[string]string{"name": w.Mark, "public-key": w.Key})
	if s := refused(err).Status; s >= 400 && s < 500 {
		// All our servers have the same key, and the company may not take it a second time under another name.
		if known := e.known(ctx, z, w.Key); known != "" {
			return group, known, nil
		}
	}
	return group, w.Mark, err
}

// known returns the name under which the account has a public key already. The company does not document how it writes
// a fingerprint, so both usual ways count.
func (e *exoscaleAPI) known(ctx context.Context, z *wire, line string) string {
	part := strings.Fields(line)
	if len(part) < 2 {
		return ""
	}
	raw, err := base64.StdEncoding.DecodeString(part[1])
	if err != nil {
		return ""
	}
	old, now := md5.Sum(raw), sha256.Sum256(raw)
	var a struct {
		Keys []struct{ Name, Fingerprint string } `json:"ssh-keys"`
	}
	_ = z.do(ctx, "GET", "/ssh-key", nil, nil, &a) // without a list there is no such key
	for _, k := range a.Keys {
		if strings.HasSuffix(strings.ReplaceAll(strings.ToLower(k.Fingerprint), ":", ""), hex.EncodeToString(old[:])) ||
			strings.HasPrefix(strings.TrimPrefix(k.Fingerprint, "SHA256:"), base64.RawStdEncoding.EncodeToString(now[:])) {
			return k.Name
		}
	}
	return ""
}

// why finds the reason for a refused server. The company documents "unavailable", but no word for a full account.
func (e *exoscaleAPI) why(ctx context.Context, z *wire, err error) error {
	r := refused(err)
	if r.Status < 400 || r.Status >= 500 {
		return err
	}
	if r.Code == "unavailable" || strings.Contains(strings.ToLower(r.Said), "capacity") {
		return errSoldOut(exoscaleName).With(err)
	}
	var a struct {
		Quotas []struct {
			Resource     string
			Usage, Limit int
		}
	}
	if z.do(ctx, "GET", "/quota", nil, nil, &a) == nil {
		for _, q := range a.Quotas {
			if q.Resource == "instance" && q.Limit >= 0 && q.Usage >= q.Limit { // -1 = no limit
				return errLimit(exoscaleName).With(err)
			}
		}
	}
	return err
}

func (e *exoscaleAPI) undo(ctx context.Context, z *wire, mark string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
	defer cancel()
	_ = e.sweep(ctx, z, mark) // both are free, and the next try sweeps again
}

// sweep deletes the security group and the SSH key of an order, the key also when the group has to stay.
func (e *exoscaleAPI) sweep(ctx context.Context, z *wire, mark string) error {
	var a struct {
		Groups []struct{ ID, Name string } `json:"security-groups"`
	}
	if err := z.do(ctx, "GET", "/security-group", nil, nil, &a); err != nil {
		return err
	}
	paths := []string{"/ssh-key/" + mark}
	for _, g := range a.Groups {
		if g.Name == mark {
			paths = append(paths, "/security-group/"+g.ID)
		}
	}
	var failed error
	for _, path := range paths {
		if _, err := e.change(ctx, z, "DELETE", path, nil); err != nil && !exoscaleMissing(err) {
			failed = err
		}
	}
	return failed
}

func exoscaleMissing(err error) bool {
	r := refused(err)
	return r.Status == http.StatusNotFound || r.Code == "not-found"
}

type exoscaleInstance struct {
	ID, State string
	Address   string `json:"public-ip"`
	Labels    map[string]string
	Snapshots []struct{ ID string }
}

func (i exoscaleInstance) machine(zone, mark string) machine {
	return machine{ID: zone + "/" + i.ID + "/" + mark, Address: i.Address, Running: i.State == "running"}
}

// find asks every zone for all of its servers: the company does not document how its own filter for labels is written.
func (e *exoscaleAPI) find(ctx context.Context, mark string) ([]machine, error) {
	zones, err := e.zones(ctx)
	if err != nil {
		return nil, err
	}
	var out []machine
	for _, z := range zones {
		var a struct{ Instances []exoscaleInstance }
		if err := e.in(z).do(ctx, "GET", "/instance", nil, nil, &a); err != nil {
			return nil, err
		}
		for _, i := range a.Instances {
			if i.Labels[exoscaleLabel] == mark && i.State != "destroyed" {
				out = append(out, i.machine(z.Name, mark))
			}
		}
	}
	return out, nil
}

// server takes an ID of ours apart, which is the zone, the ID of the company and the mark, and asks for the server.
func (e *exoscaleAPI) server(ctx context.Context, id string) (i exoscaleInstance, z *wire, zone, mark string, err error) {
	zone, rest, _ := strings.Cut(id, "/")
	own, mark, ok := strings.Cut(rest, "/")
	if !ok || own == "" || mark == "" {
		return i, nil, zone, mark, fmt.Errorf("rent: %q is no server of Exoscale", id)
	}
	if z, err = e.zone(ctx, zone); err != nil {
		return i, nil, zone, mark, err
	}
	err = z.do(ctx, "GET", "/instance/"+own, nil, nil, &i)
	if exoscaleMissing(err) || err == nil && i.State == "destroyed" {
		err = errGone
	}
	return i, z, zone, mark, err
}

func (e *exoscaleAPI) look(ctx context.Context, id string) (machine, error) {
	i, _, zone, mark, err := e.server(ctx, id)
	switch {
	case err != nil:
		return machine{}, err
	case i.State == "error":
		return machine{}, core.Conflict("server_broken", core.T("Exoscale could not start this server. Delete it and order another one.", "Exoscale bu sunucuyu başlatamadı. Bunu silip başka bir tane sipariş edin."))
	}
	return i.machine(zone, mark), nil
}

// remove deletes the server, whose disk goes with it, and then what create made for it. The company would delete its
// snapshots too, and those only a person makes: as long as there are any, nothing is deleted.
func (e *exoscaleAPI) remove(ctx context.Context, id string) error {
	var z *wire
	var mark string
	tries := 0
	err := until(ctx, func() (bool, error) {
		var i exoscaleInstance
		var err error
		i, z, _, mark, err = e.server(ctx, id)
		if errors.Is(err, errGone) {
			return true, nil
		}
		if err != nil || i.State == "destroying" || i.State == "expunging" {
			return false, err
		}
		if n := len(i.Snapshots); n > 0 {
			return false, core.Conflict("server_has_snapshots", core.Tf("Snapshots of this server at Exoscale: %d. Exoscale would delete them together with the server, so nothing was deleted. Open the server there and export the snapshots you want to keep. Then delete its snapshots there and try again.",
				"Bu sunucunun Exoscale'deki anlık görüntü (snapshot) sayısı: %d. Exoscale bunları sunucuyla birlikte silerdi, bu yüzden hiçbir şey silinmedi. Orada sunucuyu açın ve saklamak istediğiniz anlık görüntüleri dışa aktarın (export). Sonra anlık görüntülerini orada silin ve yeniden deneyin.", n))
		}
		_, err = e.change(ctx, z, "DELETE", "/instance/"+i.ID, nil)
		tries++
		// Something else may be under way with it, such as its start.
		if exoscaleMissing(err) || refused(err).Status == http.StatusConflict && tries < 20 {
			err = nil
		}
		return false, err
	})
	if err != nil {
		return err
	}
	// The company may need a moment to see that nobody uses the group any more. When a person gave it to another server
	// it stays: it costs nothing.
	for n := 0; ; n++ {
		if err = e.sweep(ctx, z, mark); err == nil {
			return nil
		}
		if s := refused(err).Status; s < 400 || s >= 500 {
			return err
		}
		if n == 5 {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(pause):
		}
	}
}
