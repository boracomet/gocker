package rent

import (
	"context"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/lazyre"
)

const (
	googleName = "Google Cloud"
	googleBase = "https://compute.googleapis.com"
	googleAPIs = "https://console.cloud.google.com/apis/enableflow?apiid=compute.googleapis.com,cloudbilling.googleapis.com,cloudresourcemanager.googleapis.com"
	googleDisk = 40 // GB of the system disk: a machine type has none of its own
)

// These steps belong to every key.
var (
	googleStepAccount = core.T("On the page Service accounts press \"Create service account\", type a name and press \"Create and continue\".", "Service accounts sayfasında \"Create service account\" düğmesine basın, bir ad yazın ve \"Create and continue\" düğmesine basın.")
	googleStepDone    = core.T("Press \"Continue\" and \"Done\".", "\"Continue\" ve \"Done\" düğmelerine basın.")
	googleStepKey     = core.T("Click the new account on the page Service accounts, open \"Keys\", press \"Add key\" and \"Create new key\", choose \"JSON\" and press \"Create\". Open the file that is downloaded and copy everything in it.", "Service accounts sayfasında yeni hesaba tıklayın, \"Keys\" sekmesini açın, \"Add key\" ve \"Create new key\" seçeneklerine basın, \"JSON\" seçin ve \"Create\" düğmesine basın. İndirilen dosyayı açıp içindeki her şeyi kopyalayın.")
	googleStepOff     = core.T("When Google Cloud says that making keys is disabled, a rule of your organization forbids it. Its administrator can switch off the rule \"Disable service account key creation\" for this project, under Organization policies.", "Google Cloud anahtar oluşturmanın kapalı olduğunu söylüyorsa kuruluşunuzun bir kuralı buna izin vermiyordur. Kuruluşun yöneticisi, Organization policies altında \"Disable service account key creation\" kuralını bu proje için kapatabilir.")
)

var googleCloud = &kind{
	ID: "google", Name: googleName, Base: googleBase, Net: true, open: openGoogle,
	Fields: []Field{{ID: "key", Secret: true, Long: true,
		Label: core.T("Key file (JSON)", "Anahtar dosyası (JSON)"),
		Help:  core.T("The whole text of the file, from the first { to the last }.", "Dosyanın bütün metni, ilk { işaretinden son } işaretine kadar.")}},
	Make: "https://console.cloud.google.com/iam-admin/serviceaccounts",
	Steps: []core.Text{
		core.Tf("Choose a project that has a billing account, open %s and switch on the three services it names.", "Faturalandırma hesabı olan bir proje seçin, %s adresini açın ve orada yazan üç hizmeti etkinleştirin.", googleAPIs),
		googleStepAccount,
		core.T("For servers choose the roles \"Compute Instance Admin (v1)\" and \"Compute Security Admin\". The second one is for the firewall rule that lets visitors in.", "Sunucular için \"Compute Instance Admin (v1)\" ve \"Compute Security Admin\" rollerini seçin. İkincisi, ziyaretçileri içeri alan güvenlik duvarı kuralı içindir."),
		googleStepDone, googleStepKey, googleStepOff,
	},
	Note: core.Tf("The price holds the server, a disk of %d GB and the public address. What the server sends to visitors costs extra for each GB. Prices are the public ones in US dollars; discounts and credits of your account are not in them.", "Fiyata sunucu, %d GB disk ve genel adres dahildir. Sunucunun ziyaretçilere gönderdiği veri için GB başına ayrıca ücret alınır. Fiyatlar ABD doları cinsinden herkese açık fiyatlardır; hesabınızın indirimleri ve kredileri hesaba katılmamıştır.", googleDisk),

	names: googleNames,
	NBase: googleNamesBase,
	NSteps: []core.Text{
		core.Tf("Choose the project that holds your domains under Cloud DNS, open %s and switch on the Cloud DNS API if it is still off.", "Alan adlarınızın Cloud DNS altında durduğu projeyi seçin, %s adresini açın ve kapalıysa Cloud DNS API hizmetini etkinleştirin.", googleNamesOn),
		googleStepAccount,
		core.T("For all domains of the project choose the role \"DNS Administrator\". For single domains choose \"DNS Reader\" here.", "Projedeki bütün alan adları için \"DNS Administrator\" rolünü seçin. Yalnızca bazı alan adları için burada \"DNS Reader\" seçin."),
		googleStepDone,
		core.T("Only for single domains: on the page Cloud DNS zones select the domain, press \"Add principal\", paste the email address of the service account under \"New principals\", choose the role \"DNS Administrator\" and press \"Save\".", "Yalnızca bazı alan adları için: Cloud DNS zones sayfasında alan adını işaretleyin, \"Add principal\" düğmesine basın, \"New principals\" altına hizmet hesabının e-posta adresini yapıştırın, \"DNS Administrator\" rolünü seçin ve \"Save\" düğmesine basın."),
		googleStepKey, googleStepOff,
	},
	NNote: core.T("Only domains in the project of the service account are found, and only public ones.", "Yalnızca hizmet hesabının projesindeki alan adları bulunur, onların da yalnızca herkese açık olanları."),
}

// googleSeries are the machine series on offer, with the disk each of them starts from: the general purpose ones made
// for a good price. The older N1, N2 and N2D get a discount during the month that the price list does not name; the C
// series and everything after it is made for special work.
var googleSeries = map[string]struct{ sku, disk, diskSKU string }{
	"e2":  {"E2", "pd-balanced", "Balanced PD Capacity"},
	"n4":  {"N4", "hyperdisk-balanced", "Hyperdisk Balanced Capacity"},
	"n4a": {"N4A", "hyperdisk-balanced", "Hyperdisk Balanced Capacity"},
	"n4d": {"N4D", "hyperdisk-balanced", "Hyperdisk Balanced Capacity"},
}

const googleTypes = "(e2|n4|n4a|n4d)-(micro|small|medium|(standard|highmem|highcpu)-[0-9]+)"

// googleShare is the part of a processor that a small E2 is billed for. The API says that it has two.
var googleShare = map[string]float64{"e2-micro": 0.25, "e2-small": 0.5, "e2-medium": 1}

const googleIP = "External IP Charge on a Standard VM"

// googlePlaces says where a region is: the API only knows its ID.
var googlePlaces = map[string][2]string{
	"africa-south1": {"Johannesburg", "ZA"}, "asia-east1": {"Changhua", "TW"}, "asia-east2": {"Hong Kong", "HK"},
	"asia-northeast1": {"Tokyo", "JP"}, "asia-northeast2": {"Osaka", "JP"}, "asia-northeast3": {"Seoul", "KR"},
	"asia-south1": {"Mumbai", "IN"}, "asia-south2": {"Delhi", "IN"}, "asia-southeast1": {"Singapore", "SG"},
	"asia-southeast2": {"Jakarta", "ID"}, "asia-southeast3": {"Bangkok", "TH"}, "australia-southeast1": {"Sydney", "AU"},
	"australia-southeast2": {"Melbourne", "AU"}, "europe-central2": {"Warsaw", "PL"}, "europe-north1": {"Hamina", "FI"},
	"europe-north2": {"Stockholm", "SE"}, "europe-southwest1": {"Madrid", "ES"}, "europe-west1": {"St. Ghislain", "BE"},
	"europe-west2": {"London", "GB"}, "europe-west3": {"Frankfurt", "DE"}, "europe-west4": {"Eemshaven", "NL"},
	"europe-west6": {"Zurich", "CH"}, "europe-west8": {"Milan", "IT"}, "europe-west9": {"Paris", "FR"},
	"europe-west10": {"Berlin", "DE"}, "europe-west12": {"Turin", "IT"}, "me-central1": {"Doha", "QA"},
	"me-central2": {"Dammam", "SA"}, "me-west1": {"Tel Aviv", "IL"}, "northamerica-northeast1": {"Montréal", "CA"},
	"northamerica-northeast2": {"Toronto", "CA"}, "northamerica-south1": {"Querétaro", "MX"}, "southamerica-east1": {"São Paulo", "BR"},
	"southamerica-west1": {"Santiago", "CL"}, "us-central1": {"Iowa", "US"}, "us-east1": {"South Carolina", "US"},
	"us-east4": {"Northern Virginia", "US"}, "us-east5": {"Columbus", "US"}, "us-south1": {"Dallas", "US"},
	"us-west1": {"Oregon", "US"}, "us-west2": {"Los Angeles", "US"}, "us-west3": {"Salt Lake City", "US"},
	"us-west4": {"Las Vegas", "US"},
}

type google struct {
	project, email, keyID    string
	key                      *rsa.PrivateKey
	http                     *http.Client
	login                    string // where a signed letter is changed into a token
	compute, billing, rights *wire

	mu    sync.Mutex
	token string
	ends  time.Time
}

var googleProjectID = lazyre.New(`^[a-z0-9][a-z0-9.:-]*$`)

func openGoogle(k key, base string, c *http.Client) (company, error) {
	var f struct {
		Type    string `json:"type"`
		Project string `json:"project_id"`
		ID      string `json:"private_key_id"`
		Key     string `json:"private_key"`
		Email   string `json:"client_email"`
	}
	wrong := core.Bad("key", "bad_key", core.T("This is not the key file of a service account. Copy the whole text of the JSON file that Google Cloud gave you.", "Bu, bir hizmet hesabının anahtar dosyası değil. Google Cloud'un verdiği JSON dosyasının bütün metnini kopyalayın."))
	if json.Unmarshal([]byte(k["key"]), &f) != nil || f.Type != "service_account" || f.Email == "" || !googleProjectID.MatchString(f.Project) {
		return nil, wrong
	}
	block, _ := pem.Decode([]byte(f.Key))
	if block == nil {
		return nil, wrong
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	private, ok := parsed.(*rsa.PrivateKey)
	if err != nil || !ok {
		return nil, wrong
	}
	g := &google{project: f.Project, email: f.Email, keyID: f.ID, key: private, http: c}
	// Every service has an address of its own. A copy of them all stands at one.
	host := func(service string) string {
		if base == googleBase {
			return "https://" + service + ".googleapis.com"
		}
		return base
	}
	at := func(service string) *wire {
		return &wire{name: googleName, base: host(service), http: c, sign: g.sign, words: googleWords, means: g.means}
	}
	g.login = host("oauth2") + "/token"
	g.compute, g.billing, g.rights = at("compute"), at("cloudbilling"), at("cloudresourcemanager")
	return g, nil
}

func (g *google) sign(r *http.Request, _ []byte) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if time.Now().After(g.ends) {
		if err := g.enter(r.Context()); err != nil {
			return err
		}
	}
	r.Header.Set("Authorization", "Bearer "+g.token)
	return nil
}

// enter changes a letter signed with the key into a token that works for an hour.
func (g *google) enter(ctx context.Context) error {
	now := time.Now()
	part := func(v any) string { raw, _ := json.Marshal(v); return base64.RawURLEncoding.EncodeToString(raw) }
	letter := part(map[string]string{"alg": "RS256", "typ": "JWT", "kid": g.keyID}) + "." + part(map[string]any{
		"iss": g.email, "scope": "https://www.googleapis.com/auth/cloud-platform", "aud": "https://oauth2.googleapis.com/token",
		"iat": now.Unix(), "exp": now.Add(time.Hour).Unix(),
	})
	sum := sha256.Sum256([]byte(letter))
	sig, err := rsa.SignPKCS1v15(nil, g.key, crypto.SHA256, sum[:])
	if err != nil {
		return err
	}
	form := url.Values{"grant_type": {"urn:ietf:params:oauth:grant-type:jwt-bearer"}, "assertion": {letter + "." + base64.RawURLEncoding.EncodeToString(sig)}}
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, g.login, strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	res, err := g.http.Do(r)
	if err != nil {
		return errAway(googleName).With(withoutAddress(err))
	}
	defer res.Body.Close()
	var a struct {
		Token  string `json:"access_token"`
		Lasts  int    `json:"expires_in"`
		Error  string `json:"error"`
		Reason string `json:"error_description"`
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err == nil {
		err = json.Unmarshal(raw, &a)
	}
	why := &refusal{Status: res.StatusCode, Code: a.Error, Said: a.Reason}
	switch {
	case strings.Contains(a.Reason, "reasonable timeframe"):
		return core.Conflict("wrong_clock", core.T("Google Cloud refused the key because the clock of this machine is wrong. Set the time, then try again.", "Google Cloud, bu makinenin saati yanlış olduğu için anahtarı reddetti. Saati düzeltip yeniden deneyin.")).With(why)
	case a.Error != "" && res.StatusCode < 500 && res.StatusCode != http.StatusTooManyRequests:
		return errKey(googleName).With(why)
	case err != nil || a.Token == "":
		return errAway(googleName).With(why)
	}
	g.token, g.ends = a.Token, now.Add(time.Duration(a.Lasts)*time.Second-time.Minute)
	return nil
}

// googleWords reads a refusal, and in the same way the error in an operation that failed later.
func googleWords(_ int, raw []byte) (code, said string) {
	var a struct {
		Error struct {
			Message, Status string
			Errors          []struct{ Reason, Code, Message string }
			Details         []struct{ Reason string }
		}
	}
	if json.Unmarshal(raw, &a) != nil {
		return "", ""
	}
	code, said = a.Error.Status, a.Error.Message
	if e := a.Error.Errors; len(e) > 0 {
		code = e[0].Reason + e[0].Code
		if said == "" {
			said = e[0].Message
		}
	}
	for _, d := range a.Error.Details {
		if d.Reason != "" {
			return d.Reason, said
		}
	}
	return code, said
}

func (g *google) means(_ int, code, _ string) *core.Error {
	switch code {
	case "ZONE_RESOURCE_POOL_EXHAUSTED", "ZONE_RESOURCE_POOL_EXHAUSTED_WITH_DETAILS", "REGION_RESOURCE_POOL_EXHAUSTED_WITH_DETAILS", "RESOURCE_POOL_EXHAUSTED", "POOL_CAPACITY_INSUFFICIENT":
		return errSoldOut(googleName)
	case "QUOTA_EXCEEDED", "quotaExceeded", "LIMIT_EXCEEDED":
		return errLimit(googleName)
	case "rateLimitExceeded", "RATE_LIMIT_EXCEEDED":
		return errAway(googleName)
	case "BILLING_DISABLED":
		return errUnpaid(googleName)
	case "SERVICE_DISABLED", "accessNotConfigured":
		return core.Conflict("api_off", core.Tf("A service that is needed is still switched off in this project. Open %s, switch on what it names, wait a few minutes and try again.", "Gereken bir hizmet bu projede henüz kapalı. %s adresini açın, orada yazanları etkinleştirin, birkaç dakika bekleyip yeniden deneyin.", googleAPIs+"&project="+url.QueryEscape(g.project)))
	}
	return nil
}

func (g *google) at(p string) string { return "/compute/v1/projects/" + g.project + p }

func (g *google) check(ctx context.Context) error {
	if err := g.compute.do(ctx, "GET", g.at(""), nil, nil, nil); err != nil {
		return err
	}
	if err := g.billing.do(ctx, "GET", "/v1/services/6F81-5844-456A/skus", url.Values{"pageSize": {"1"}}, nil, nil); err != nil {
		return err
	}
	if err := g.compute.do(ctx, "GET", g.at("/global/networks/default"), nil, nil, nil); refused(err).Status == http.StatusNotFound {
		return core.Conflict("no_network", core.T("This project has no network with the name default. Create one under VPC networks at Google Cloud, with automatic subnets, and try again.", "Bu projede default adında bir ağ yok. Google Cloud'da VPC networks altında, alt ağları otomatik olan bir ağ oluşturup yeniden deneyin.")).With(err)
	} else if err != nil {
		return err
	}
	need := []string{"compute.instances.create", "compute.instances.delete", "compute.instances.setMetadata", "compute.instances.setLabels", "compute.instances.setTags",
		"compute.disks.create", "compute.disks.delete", "compute.subnetworks.use", "compute.subnetworks.useExternalIp", "compute.firewalls.create", "compute.firewalls.delete", "compute.networks.updatePolicy"}
	var has struct{ Permissions []string }
	err := g.rights.do(ctx, "POST", "/v3/projects/"+g.project+":testIamPermissions", nil, map[string]any{"permissions": need}, &has)
	if err == nil && len(has.Permissions) < len(need) {
		return errRights(googleName)
	}
	return err
}

// googlePages asks for every page of a list.
func googlePages[T any](ctx context.Context, w *wire, p string, q url.Values) (out []T, err error) {
	for {
		var raw json.RawMessage
		if err := w.do(ctx, "GET", p, q, nil, &raw); err != nil {
			return nil, err
		}
		var page T
		var next struct{ NextPageToken string }
		if err := errors.Join(json.Unmarshal(raw, &page), json.Unmarshal(raw, &next)); err != nil {
			return nil, errAway(w.name).With(err)
		}
		out = append(out, page)
		if next.NextPageToken == "" {
			return out, nil
		}
		q.Set("pageToken", next.NextPageToken)
	}
}

// googleType is a machine type in one zone.
type googleType struct {
	Name, Zone, Architecture string
	GuestCpus                int
	MemoryMb                 int64
	IsSharedCpu              bool
	Deprecated               struct{ State string }
	region                   string
}

func (t googleType) arch() string {
	if t.Architecture == "ARM64" {
		return "arm64"
	}
	return "amd64"
}

func (t googleType) series() string { s, _, _ := strings.Cut(t.Name, "-"); return s }

// types lists the machine types whose name matches, in every zone that works, in the order of the zones.
func (g *google) types(ctx context.Context, name string) (out []googleType, err error) {
	zones, err := googlePages[struct {
		Items []struct{ Name, Region, Status string }
	}](ctx, g.compute, g.at("/zones"), url.Values{})
	if err != nil {
		return nil, err
	}
	region := map[string]string{}
	for _, p := range zones {
		for _, z := range p.Items {
			if z.Status == "UP" {
				region[z.Name] = path.Base(z.Region)
			}
		}
	}
	pages, err := googlePages[struct {
		Items map[string]struct{ MachineTypes []googleType }
	}](ctx, g.compute, g.at("/aggregated/machineTypes"), url.Values{"filter": {`name eq "` + name + `"`}})
	if err != nil {
		return nil, err
	}
	for _, p := range pages {
		for _, scope := range p.Items {
			for _, t := range scope.MachineTypes {
				t.Zone = path.Base(t.Zone)
				t.region = region[t.Zone]
				if t.region != "" && (t.Deprecated.State == "" || t.Deprecated.State == "ACTIVE") {
					out = append(out, t)
				}
			}
		}
	}
	slices.SortFunc(out, func(a, b googleType) int { return strings.Compare(a.Zone+a.Name, b.Zone+b.Name) })
	return out, nil
}

var googleFamily = lazyre.New(`^(?:(debian)-(\d+)|(ubuntu)-(\d\d)(\d\d)-lts)(?:-amd64|-arm64)?$`)

// systems finds the images, by system and processor.
func (g *google) systems(ctx context.Context) (map[string]map[string]string, error) {
	out := map[string]map[string]string{}
	for _, project := range []string{"ubuntu-os-cloud", "debian-cloud"} {
		pages, err := googlePages[struct {
			Items []struct {
				Family, Architecture string
				Deprecated           struct{ State string }
			}
		}](ctx, g.compute, "/compute/v1/projects/"+project+"/global/images", url.Values{"filter": {`family eq "(debian-[0-9]+|ubuntu-[0-9]+-lts)(-amd64|-arm64)?"`}})
		if err != nil {
			return nil, err
		}
		for _, p := range pages {
			for _, i := range p.Items {
				m := googleFamily.FindStringSubmatch(i.Family)
				if m == nil || i.Deprecated.State != "" && i.Deprecated.State != "ACTIVE" {
					continue
				}
				id := systemID(m[1], m[2])
				if m[3] != "" {
					id = systemID(m[3], m[4]+"."+m[5])
				}
				if id == "" {
					continue
				}
				if out[id] == nil {
					out[id] = map[string]string{}
				}
				out[id][googleType{Architecture: i.Architecture}.arch()] = "projects/" + project + "/global/images/family/" + i.Family
			}
		}
	}
	return out, nil
}

// prices reads the price list: for an hour, by the name of the article and the region.
func (g *google) prices(ctx context.Context) (map[string]map[string]float64, error) {
	out := map[string]map[string]float64{googleIP: {}}
	for _, s := range googleSeries {
		out[s.sku+" Instance Core"], out[s.sku+" Instance Ram"], out[s.diskSKU] = map[string]float64{}, map[string]float64{}, map[string]float64{}
	}
	// Addresses are an article of Compute Engine, as far as it is known. Networking is only asked when they are not there.
	for _, service := range []string{"6F81-5844-456A", "E505-1604-58F8"} {
		pages, err := googlePages[struct{ Skus []googleSKU }](ctx, g.billing, "/v1/services/"+service+"/skus", url.Values{"currencyCode": {"USD"},
			"fields": {"nextPageToken,skus(description,serviceRegions,category/usageType,pricingInfo/pricingExpression(usageUnit,tieredRates))"}})
		if err != nil {
			return nil, err
		}
		for _, p := range pages {
			for _, s := range p.Skus {
				name, _, _ := strings.Cut(s.Description, " running in ")
				name, _, _ = strings.Cut(name, " in ")
				if hour, ok := s.hour(); ok && out[name] != nil {
					for _, region := range s.ServiceRegions {
						out[name][region] = max(out[name][region], hour)
					}
				}
			}
		}
		if len(out[googleIP]) > 0 {
			return out, nil
		}
	}
	return nil, core.Unavailable("no_prices", core.T("The price list of Google Cloud does not say what a public address costs, so no complete price can be shown.", "Google Cloud'un fiyat listesi genel bir adresin ücretini söylemiyor, bu yüzden tam bir fiyat gösterilemiyor."))
}

type googleSKU struct {
	Description    string
	ServiceRegions []string
	Category       struct{ UsageType string }
	PricingInfo    []struct {
		PricingExpression struct {
			UsageUnit   string
			TieredRates []struct {
				UnitPrice struct {
					Units string
					Nanos float64
				}
			}
		}
	}
}

// hour is the price for one hour. When there are steps, the last one counts, so that a free start for the whole
// account hides nothing. An unknown unit gives no price.
func (s googleSKU) hour() (float64, bool) {
	if s.Category.UsageType != "OnDemand" || len(s.PricingInfo) == 0 {
		return 0, false
	}
	x := s.PricingInfo[len(s.PricingInfo)-1].PricingExpression
	if len(x.TieredRates) == 0 {
		return 0, false
	}
	p := x.TieredRates[len(x.TieredRates)-1].UnitPrice
	units, _ := strconv.ParseFloat(p.Units, 64) // "" is nothing
	price := units + p.Nanos/1e9
	switch x.UsageUnit {
	case "h", "GiBy.h":
		return price, price > 0
	case "GiBy.mo":
		return price / 730, price > 0
	}
	return 0, false
}

func (g *google) offers(ctx context.Context) (Offers, error) {
	o := Offers{Currency: "USD"}
	prices, err := g.prices(ctx)
	if err != nil {
		return o, err
	}
	types, err := g.types(ctx, googleTypes)
	if err != nil {
		return o, err
	}
	systems, err := g.systems(ctx)
	if err != nil {
		return o, err
	}
	for id, images := range systems {
		if images["amd64"] != "" && images["arm64"] != "" {
			o.Systems = append(o.Systems, System{id, systemName(id)})
		}
	}
	address := 0.0 // one price everywhere
	for _, p := range prices[googleIP] {
		address = max(address, p)
	}
	places, sizes := map[string]bool{}, map[string]int{}
	for _, t := range types {
		s := googleSeries[t.series()]
		cores := float64(t.GuestCpus)
		if t.IsSharedCpu {
			cores = googleShare[t.Name]
		}
		core, ram, disk := prices[s.sku+" Instance Core"][t.region], prices[s.sku+" Instance Ram"][t.region], prices[s.diskSKU][t.region]
		if cores == 0 || core == 0 || ram == 0 || disk == 0 {
			continue
		}
		hour := cores*core + float64(t.MemoryMb)/1024*ram + googleDisk*disk + address
		n, ok := sizes[t.Name]
		if !ok {
			n = len(o.Sizes)
			sizes[t.Name] = n
			o.Sizes = append(o.Sizes, Size{ID: t.Name, Name: t.Name, Cores: t.GuestCpus, Memory: t.MemoryMb << 20, Disk: googleDisk * gb, Arch: t.arch(), Own: !t.IsSharedCpu, Prices: map[string]Price{}})
		}
		o.Sizes[n].Prices[t.region] = Price{Month: strconv.FormatFloat(hour*730, 'f', 2, 64), Hour: strconv.FormatFloat(hour, 'f', 5, 64)}
		if !places[t.region] {
			places[t.region] = true
			p := Place{ID: t.region, Name: t.region}
			if known, ok := googlePlaces[t.region]; ok {
				p.Name, p.Country = known[0], known[1]
			}
			o.Places = append(o.Places, p)
		}
	}
	return o, nil
}

// do sends a change and waits until Google has made it.
func (g *google) do(ctx context.Context, method, p string, in any) error {
	var op struct {
		Name, Status, Zone string
		Error              json.RawMessage
	}
	if err := g.compute.do(ctx, method, g.at(p), nil, in, &op); err != nil {
		return err
	}
	where := "/global/operations/"
	if op.Zone != "" {
		where = "/zones/" + path.Base(op.Zone) + "/operations/"
	}
	return until(ctx, func() (bool, error) {
		if op.Status != "DONE" {
			if err := g.compute.do(ctx, "GET", g.at(where+op.Name), nil, nil, &op); err != nil {
				// The change itself was accepted and may still happen. This is no refusal of it, whatever the status.
				return false, errAway(googleName).With(errors.New(err.Error()))
			}
		}
		if op.Status == "DONE" && len(op.Error) > 0 {
			return false, g.compute.no(http.StatusConflict, slices.Concat([]byte(`{"error":`), op.Error, []byte("}")))
		}
		return op.Status == "DONE", nil
	})
}

// googleLabel makes a name Google accepts: it has to begin with a letter.
func googleLabel(s string) string {
	if s == "" || s[0] < 'a' || s[0] > 'z' {
		return "s-" + s
	}
	return s
}

// googleID is the zone, the name and the mark of a server. The firewall rule and the disk are called like the mark, so
// that they are found when the server itself is gone, and nothing of somebody else has the same name.
func googleID(zone, name, mark string) string { return zone + "/" + name + "/" + mark }

func googleParts(id string) (zone, name, mark string) {
	p := strings.SplitN(id+"//", "/", 4)
	return p[0], p[1], p[2]
}

// create tries one zone of the place after the other as long as they are sold out. A repeated order is harmless: all
// zones are asked for the server first, and in its zone a name can only be there once. A request ID would not do,
// because with the same one Google might go on answering a second try with the failure of the first.
func (g *google) create(ctx context.Context, w wish) (machine, error) {
	types, err := g.types(ctx, w.Size)
	if err != nil {
		return machine{}, err
	}
	systems, err := g.systems(ctx)
	if err != nil {
		return machine{}, err
	}
	types = slices.DeleteFunc(types, func(t googleType) bool { return t.region != w.Place || systems[w.System][t.arch()] == "" })
	for _, t := range types {
		if m, err := g.look(ctx, googleID(t.Zone, googleLabel(w.Name), w.Mark)); !errors.Is(err, errGone) {
			return m, err
		}
	}
	err = errSoldOut(googleName)
	for _, t := range types {
		id := googleID(t.Zone, googleLabel(w.Name), w.Mark)
		if err = g.order(ctx, w, t, systems[w.System][t.arch()]); err == nil {
			return machine{ID: id}, nil
		}
		no := refused(err)
		if googleThere(err) {
			if m, e := g.look(ctx, id); !errors.Is(e, errGone) {
				return m, e
			}
		}
		var told *core.Error
		sold := errors.As(err, &told) && told.Code == "sold_out"
		if !sold && (no.Status < 400 || no.Status > 499) {
			return machine{}, err // Nobody knows whether it is there: find will tell.
		}
		if e := g.remove(ctx, id); e != nil {
			return machine{}, errors.Join(err, e)
		}
		if !sold {
			break
		}
	}
	return machine{}, err
}

// googleThere tells whether something was refused because it exists.
func googleThere(err error) bool {
	code := refused(err).Code
	return code == "alreadyExists" || code == "RESOURCE_ALREADY_EXISTS"
}

func (g *google) order(ctx context.Context, w wish, t googleType, image string) error {
	own := googleLabel(w.Mark)
	err := g.do(ctx, "POST", "/global/firewalls", map[string]any{
		"name": own, "description": "Lets visitors reach the server " + googleLabel(w.Name), "network": "global/networks/default", "direction": "INGRESS",
		"sourceRanges": []string{"0.0.0.0/0"}, "targetTags": []string{own},
		"allowed": []any{map[string]any{"IPProtocol": "tcp", "ports": []string{"22", "80", "443"}}},
	})
	if err != nil && !googleThere(err) {
		return err
	}
	series, labels := googleSeries[t.series()], map[string]string{"gocker": w.Mark}
	disk := map[string]any{"diskName": own, "diskSizeGb": strconv.Itoa(googleDisk), "diskType": "zones/" + t.Zone + "/diskTypes/" + series.disk, "sourceImage": image, "labels": labels}
	card := map[string]any{"network": "global/networks/default", "accessConfigs": []any{map[string]string{"type": "ONE_TO_ONE_NAT", "name": "External NAT"}}}
	if series.disk == "hyperdisk-balanced" {
		disk["provisionedIops"], disk["provisionedThroughput"] = "3000", "140" // what is included in the price of its size
		card["nicType"] = "GVNIC"                                              // these series know no other
	}
	return g.do(ctx, "POST", "/zones/"+t.Zone+"/instances", map[string]any{
		"name": googleLabel(w.Name), "machineType": "zones/" + t.Zone + "/machineTypes/" + t.Name, "labels": labels,
		"tags":              map[string]any{"items": []string{own}},
		"disks":             []any{map[string]any{"boot": true, "autoDelete": true, "initializeParams": disk}},
		"networkInterfaces": []any{card},
		"metadata": map[string]any{"items": []any{
			map[string]string{"key": "ssh-keys", "value": "root:" + w.Key},
			map[string]string{"key": "enable-oslogin", "value": "FALSE"}, // with it the line above would not count
			map[string]string{"key": "startup-script", "value": googleStart(w.Script)},
		}},
	})
}

// googleStart wraps the script, because Google runs it at every start and we want it once. In between it opens SSH for
// root with a key, which some images refuse. For sshd the first value counts, so it goes above everything else.
func googleStart(script string) string {
	return `#!/bin/sh
f=/var/lib/gocker-first-start
[ -e "$f" ] && exit 0
sed -i '1i PermitRootLogin prohibit-password' /etc/ssh/sshd_config
systemctl --no-block try-reload-or-restart ssh
base64 -d > "$f" <<'end'
` + base64.StdEncoding.EncodeToString([]byte(script)) + `
end
chmod 700 "$f"
exec "$f"
`
}

type googleInstance struct {
	Name, Zone, Status string
	Labels             map[string]string
	NetworkInterfaces  []struct{ AccessConfigs []struct{ NatIP string } }
}

func (i googleInstance) machine() machine {
	m := machine{ID: googleID(path.Base(i.Zone), i.Name, i.Labels["gocker"]), Running: i.Status == "RUNNING"}
	for _, n := range i.NetworkInterfaces {
		for _, a := range n.AccessConfigs {
			m.Address = a.NatIP
		}
	}
	return m
}

// find does not know anything when a zone is missing in the answer: Google says so in a warning, and a server there
// would be forgotten.
func (g *google) find(ctx context.Context, mark string) (out []machine, err error) {
	type warning struct{ Code string }
	pages, err := googlePages[struct {
		Warning      warning
		Unreachables []string
		Items        map[string]struct {
			Warning   warning
			Instances []googleInstance
		}
	}](ctx, g.compute, g.at("/aggregated/instances"), url.Values{"filter": {fmt.Sprintf("labels.gocker = %q", mark)}})
	for _, p := range pages {
		said := append(p.Unreachables, p.Warning.Code)
		for _, scope := range p.Items {
			said = append(said, scope.Warning.Code)
			for _, i := range scope.Instances {
				if i.Labels["gocker"] == mark {
					out = append(out, i.machine())
				}
			}
		}
		for _, s := range said {
			if s != "" && s != "NO_RESULTS_ON_PAGE" {
				return nil, errAway(googleName).With(fmt.Errorf("some servers are not listed: %s", s))
			}
		}
	}
	return out, err
}

func (g *google) look(ctx context.Context, id string) (machine, error) {
	zone, name, mark := googleParts(id)
	var i googleInstance
	err := g.compute.do(ctx, "GET", g.at("/zones/"+zone+"/instances/"+name), nil, nil, &i)
	if refused(err).Status == http.StatusNotFound || err == nil && i.Labels["gocker"] != mark {
		return machine{}, errGone // or another server got its name since
	}
	if err != nil {
		return machine{}, err
	}
	return i.machine(), nil
}

func (g *google) remove(ctx context.Context, id string) error {
	zone, name, mark := googleParts(id)
	if mark == "" {
		return fmt.Errorf("rent: %q is no server at %s", id, googleName)
	}
	own := googleLabel(mark)
	paths := []string{"/zones/" + zone + "/disks/" + own, "/global/firewalls/" + own}
	if _, err := g.look(ctx, id); err == nil {
		paths = slices.Insert(paths, 0, "/zones/"+zone+"/instances/"+name)
	} else if !errors.Is(err, errGone) {
		return err
	}
	for _, p := range paths {
		if err := g.do(ctx, "DELETE", p, nil); err != nil && refused(err).Status != http.StatusNotFound {
			return err
		}
	}
	return nil
}
