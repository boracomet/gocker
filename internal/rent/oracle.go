package rent

import (
	"context"
	"crypto"
	"crypto/md5"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"maps"
	"math/big"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/lazyre"
)

const (
	oracleName  = "Oracle Cloud"
	oracleTag   = "gocker"      // the freeform tag with the mark of an order
	oracleNet   = "network"     // what the same tag says on the network all our servers of a region share
	oracleOwn   = "gocker-disk" // a second tag, only on disks: see claim
	oracleDisk  = 50            // GB of the system disk: the smallest there is. Oracle rents it apart from the server
	oracleSpeed = 10            // performance units per GB of it, which Oracle calls balanced
	oracleMicro = "VM.Standard.E2.1.Micro"
	oracleCosts = "https://apexapps.oracle.com" // the public price list, which wants no key
)

// oraclePolicy lets a key work in one compartment and only look at the list of places outside of it.
const oraclePolicy = `Allow group gocker to manage instance-family in compartment gocker
Allow group gocker to manage volume-family in compartment gocker
Allow group gocker to manage virtual-network-family in compartment gocker
Allow group gocker to read app-catalog-listing in compartment gocker
Allow group gocker to manage compute-capacity-reports in tenancy
Allow group gocker to inspect compartments in tenancy
Allow group gocker to inspect tenancies in tenancy`

// oracle is built from the API descriptions behind https://docs.oracle.com/en-us/iaas/api/ (Core Services, Identity) and,
// for the prices, from https://docs.oracle.com/en-us/iaas/Content/Billing/Tasks/signingup_topic-Estimating_Costs.htm.
var oracle = &kind{
	ID: "oracle", Name: oracleName,
	Fields: []Field{
		{ID: "config", Label: core.T("Configuration file", "Yapılandırma dosyası"), Long: true, Example: "[DEFAULT]\nuser=ocid1.user.oc1..aaaa\nfingerprint=12:34:56:78\ntenancy=ocid1.tenancy.oc1..aaaa\nregion=eu-frankfurt-1",
			Help: core.T("The text Oracle shows under “Configuration file preview” after you added the key.", "Anahtarı ekledikten sonra Oracle'ın “Configuration file preview” altında gösterdiği metin.")},
		{ID: "key", Label: core.T("Private key", "Özel anahtar"), Secret: true, Long: true,
			Help: core.T("Everything in the file you downloaded there. It ends with .pem.", "Oradan indirdiğiniz dosyanın tamamı. Adı .pem ile biter.")},
		{ID: "compartment", Label: core.T("Compartment OCID", "Compartment OCID"), Example: "ocid1.compartment.oc1..aaaa",
			Help: core.T("The folder of your Oracle account in which the servers are made.", "Oracle hesabınızda sunucuların oluşturulacağı klasör.")},
	},
	Make: "https://cloud.oracle.com/identity/compartments",
	Steps: []core.Text{
		core.T("Sign in to Oracle Cloud, open “Identity & Security”, then “Compartments”, and click “Create compartment”. Type gocker as the name and anything as the description. Open the new compartment and copy its OCID.",
			"Oracle Cloud'da oturum açın, “Identity & Security”, ardından “Compartments” sayfasını açıp “Create compartment” düğmesine tıklayın. Ad olarak gocker, açıklama olarak istediğinizi yazın. Yeni compartment'ı açıp OCID değerini kopyalayın."),
		core.T("Open “Identity & Security”, then “Domains”, and choose the domain “Default”. Create a group with the name gocker there. Then create a user and tick the group gocker for it.",
			"“Identity & Security”, ardından “Domains” sayfasını açın ve “Default” alanını seçin. Orada gocker adında bir grup oluşturun. Sonra bir kullanıcı oluşturup gocker grubunu işaretleyin."),
		core.Tf("Open “Identity & Security”, then “Policies”, and click “Create Policy”. Type a name and a description, choose the root compartment, switch on “Show manual editor” and paste this: %s",
			"“Identity & Security”, ardından “Policies” sayfasını açın ve “Create Policy” düğmesine tıklayın. Bir ad ve açıklama yazın, en üstteki (root) compartment'ı seçin, “Show manual editor” seçeneğini açın ve şunu yapıştırın: %s", oraclePolicy),
		core.T("Open the new user, then “API keys”, and click “Add API key”. Choose “Generate API key pair”, click “Download private key” and then “Add”.",
			"Yeni kullanıcıyı, ardından “API keys” bölümünü açın ve “Add API key” düğmesine tıklayın. “Generate API key pair” seçin, “Download private key” ve ardından “Add” düğmesine tıklayın."),
		core.T("Copy the text under “Configuration file preview” and paste it here, together with the content of the downloaded file and the OCID.",
			"“Configuration file preview” altındaki metni kopyalayın ve indirdiğiniz dosyanın içeriği ve OCID ile birlikte buraya yapıştırın."),
	},
	Note: core.Tf("The price is Oracle's list price in US dollars for a server that runs the whole month, counted as 730 hours. It holds the system disk of %d GB and the public IPv4 address. Oracle gives a part of it to every account for free, but only in its home region: Arm servers of the kind A1 with 2 cores and 12 GB of memory together, two servers of the kind E2.1.Micro, and 200 GB of disks. The price shown here does not take that off, except for E2.1.Micro. Traffic to the internet beyond 10 TB a month costs extra. Oracle may take back free servers that do nothing for a week. Accounts without a paid plan often find the free sizes sold out. If you delete a server at Oracle and keep its system disk there, deleting the server here deletes that disk too, unless another server uses it. Disks, backups and reserved addresses that you add at Oracle yourself stay when the server is deleted here, and may go on costing money.",
		"Fiyat, bütün ay (730 saat) çalışan bir sunucu için Oracle'ın ABD doları cinsinden liste fiyatıdır. %d GB sistem diskini ve genel IPv4 adresini içerir. Oracle her hesaba bunun bir bölümünü ücretsiz verir, ama yalnızca hesabın ana bölgesinde (home region): toplam 2 çekirdek ve 12 GB belleğe kadar A1 türü Arm sunucular, iki adet E2.1.Micro sunucu ve 200 GB disk. Burada gösterilen fiyattan bu, E2.1.Micro dışında düşülmez. İnternete giden trafiğin ayda 10 TB'ı aşan kısmı ayrıca ücretlidir. Oracle bir hafta boyunca boş duran ücretsiz sunucuları geri alabilir. Ücretli planı olmayan hesaplarda ücretsiz boyutlar sık sık tükenmiş olur. Bir sunucuyu Oracle'da silip sistem diskini orada bırakırsanız, sunucuyu buradan sildiğinizde o disk de silinir; başka bir sunucu kullanıyorsa kalır. Oracle'da kendiniz eklediğiniz diskler, yedekler ve ayrılmış adresler sunucu buradan silinince kalır ve ücretlendirilmeye devam edebilir.", oracleDisk),
	Net:  true,
	Base: "https://iaas.us-ashburn-1.oraclecloud.com",
	open: openOracle,
}

type oracleAPI struct {
	base                               string
	http                               *http.Client
	tenancy, user, region, compartment string
	key                                *rsa.PrivateKey
	print                              string // the fingerprint of the key
}

func openOracle(k key, base string, c *http.Client) (company, error) {
	a := &oracleAPI{base: base, http: c, compartment: strings.TrimSpace(k["compartment"])}
	for line := range strings.Lines(k["config"]) {
		name, value, _ := strings.Cut(line, "=")
		value = strings.TrimSpace(value)
		switch strings.TrimSpace(name) {
		case "tenancy":
			a.tenancy = value
		case "user":
			a.user = value
		case "region":
			a.region = value
		}
	}
	// The region becomes a part of the address, so nothing else may stand there.
	if a.user == "" || a.region == "" || strings.Trim(a.region, "abcdefghijklmnopqrstuvwxyz0123456789-") != "" || !strings.HasPrefix(a.tenancy, "ocid1.tenancy.") {
		return nil, core.Bad("config", "bad_key", core.T("Paste the whole text Oracle shows under “Configuration file preview”. It names the user, the tenancy and the region.",
			"Oracle'ın “Configuration file preview” altında gösterdiği metnin tamamını yapıştırın. İçinde user, tenancy ve region yazar."))
	}
	if !strings.HasPrefix(a.tenancy, "ocid1.tenancy.oc1.") {
		return nil, core.Bad("config", "bad_key", core.T("This account belongs to a separate cloud of Oracle, such as the one for governments. Only the public one works here.",
			"Bu hesap Oracle'ın devletler için olan gibi ayrı bir bulutuna ait. Burada yalnızca herkese açık olan çalışır."))
	}
	if !strings.HasPrefix(a.compartment, "ocid1.compartment.") && a.compartment != a.tenancy {
		return nil, core.Bad("compartment", "bad_key", core.T("This is not the OCID of a compartment. It begins with ocid1.compartment.", "Bu bir compartment OCID'si değil. ocid1.compartment ile başlar."))
	}
	if block, _ := pem.Decode([]byte(strings.TrimSpace(k["key"]))); block != nil {
		if k, err := x509.ParsePKCS8PrivateKey(block.Bytes); err == nil {
			a.key, _ = k.(*rsa.PrivateKey) // nil when it is of another kind
		} else {
			a.key, _ = x509.ParsePKCS1PrivateKey(block.Bytes) // nil when it is neither
		}
	}
	if a.key == nil {
		return nil, core.Bad("key", "bad_key", core.T("This is not a private key without a password. Paste the whole file that ends with .pem, from the line with BEGIN to the line with END.",
			"Bu, parolasız bir özel anahtar değil. .pem ile biten dosyanın tamamını, BEGIN satırından END satırına kadar yapıştırın."))
	}
	public, err := x509.MarshalPKIXPublicKey(&a.key.PublicKey)
	if err != nil {
		return nil, err
	}
	a.print = strings.ReplaceAll(fmt.Sprintf("% x", md5.Sum(public)), " ", ":")
	return a, nil
}

// wire speaks with one service in one region. The token, if there is one, makes a repeated request harmless.
func (c *oracleAPI) wire(service, region, token string) *wire {
	host := service + "." + region + ".oraclecloud.com"
	if service == "identity" {
		host = service + "." + region + ".oci.oraclecloud.com"
	}
	base := c.base
	if base == oracle.Base {
		base = "https://" + host
	}
	return &wire{name: oracleName, base: base + "/20160918", http: c.http, words: oracleWords, means: oracleMeans, sign: func(r *http.Request, body []byte) error {
		if token != "" {
			r.Header.Set("opc-retry-token", token)
		}
		r.Host = host
		return c.sign(r, body)
	}}
}

// sign follows https://docs.oracle.com/en-us/iaas/Content/API/Concepts/signingrequests.htm.
func (c *oracleAPI) sign(r *http.Request, body []byte) error {
	r.URL.RawQuery = strings.ReplaceAll(r.URL.RawQuery, "+", "%20") // a space, as the examples of Oracle write it
	r.Header.Set("Date", time.Now().UTC().Format(http.TimeFormat))
	names := []string{"date", "(request-target)", "host"}
	values := []string{r.Header.Get("Date"), strings.ToLower(r.Method) + " " + r.URL.RequestURI(), r.Host}
	if r.Method == http.MethodPost || r.Method == http.MethodPut {
		sum := sha256.Sum256(body)
		r.Header.Set("X-Content-Sha256", base64.StdEncoding.EncodeToString(sum[:]))
		names = append(names, "x-content-sha256", "content-type", "content-length")
		values = append(values, r.Header.Get("X-Content-Sha256"), r.Header.Get("Content-Type"), strconv.Itoa(len(body)))
	}
	lines := make([]string, len(names))
	for i := range names {
		lines[i] = names[i] + ": " + values[i]
	}
	sum := sha256.Sum256([]byte(strings.Join(lines, "\n")))
	signature, err := rsa.SignPKCS1v15(rand.Reader, c.key, crypto.SHA256, sum[:])
	if err != nil {
		return err
	}
	r.Header.Set("Authorization", fmt.Sprintf(`Signature version="1",keyId="%s/%s/%s",algorithm="rsa-sha256",headers="%s",signature="%s"`,
		c.tenancy, c.user, c.print, strings.Join(names, " "), base64.StdEncoding.EncodeToString(signature)))
	return nil
}

func oracleWords(_ int, body []byte) (code, said string) {
	var x struct{ Code, Message string }
	_ = json.Unmarshal(body, &x) // what is no JSON has no words
	return x.Code, x.Message
}

// oracleMeans goes by https://docs.oracle.com/en-us/iaas/Content/API/References/apierrors.htm. That a place is full has no
// code of its own there, only its words.
func oracleMeans(_ int, code, said string) *core.Error {
	if said := strings.ToLower(said); code == "OutOfHostCapacity" || strings.Contains(said, "out of host capacity") || strings.Contains(said, "out of capacity") {
		return errSoldOut(oracleName)
	}
	switch code {
	case "LimitExceeded", "QuotaExceeded":
		if strings.Contains(said, "vcn") {
			return errRefused(oracleName, said) // no room for the network: deleting a server would not help
		}
		return errLimit(oracleName)
	case "NotAuthorizedOrNotFound", "RelatedResourceNotAuthorizedOrNotFound", "NotAuthorizedOrResourceAlreadyExists":
		return errRights(oracleName) // Oracle does not say which of the two it is
	case "SignUpRequired":
		return errRefused(oracleName, said)
	}
	return nil
}

// oraclePage remembers where a list goes on: Oracle says it in a header.
type oraclePage struct {
	next http.RoundTripper
	page string
}

func (p *oraclePage) RoundTrip(r *http.Request) (*http.Response, error) {
	res, err := p.next.RoundTrip(r)
	if err == nil {
		p.page = res.Header.Get("opc-next-page")
	}
	return res, err
}

// oracleAll asks for a list until its last page. The parameters stand in pairs.
func oracleAll[T any](ctx context.Context, w *wire, path string, pairs ...string) (out []T, err error) {
	q := url.Values{}
	for i := 0; i < len(pairs); i += 2 {
		q.Set(pairs[i], pairs[i+1])
	}
	at, asks := &oraclePage{next: w.http.Transport}, *w.http
	if at.next == nil {
		at.next = http.DefaultTransport
	}
	asks.Transport = at
	paged := *w
	paged.http = &asks
	for {
		var part []T
		if err = paged.do(ctx, http.MethodGet, path, q, nil, &part); err != nil {
			return nil, err
		}
		out = append(out, part...)
		if at.page == "" {
			return out, nil
		}
		q.Set("page", at.page)
	}
}

// oracleThing holds what we read of everything Oracle has there.
type oracleThing struct {
	ID                 string            `json:"id"`
	State              string            `json:"lifecycleState"`
	Tags               map[string]string `json:"freeformTags"`
	AvailabilityDomain string            `json:"availabilityDomain"`
	Routes             string            `json:"defaultRouteTableId"`    // of a network
	Rules              string            `json:"defaultSecurityListId"`  // of a network
	InstanceID         string            `json:"instanceId"`             // of an attachment
	VnicID             string            `json:"vnicId"`                 // of an attachment
	BootVolumeID       string            `json:"bootVolumeId"`           // of an attachment
	Address            string            `json:"publicIp"`               // of a connection to a network
	System             string            `json:"operatingSystemVersion"` // of an image
	Name               string            `json:"displayName"`
	Compartment        string            `json:"compartmentId"`
}

type oracleRegion struct {
	Name   string `json:"regionName"`
	Status string `json:"status"`
	Home   bool   `json:"isHomeRegion"`
}

func (c *oracleAPI) regions(ctx context.Context) ([]oracleRegion, error) {
	list, err := oracleAll[oracleRegion](ctx, c.wire("identity", c.region, ""), "/tenancies/"+c.tenancy+"/regionSubscriptions")
	return slices.DeleteFunc(list, func(r oracleRegion) bool { return r.Status != "READY" }), err
}

// each does the same in every region of the account, a few at a time.
func (c *oracleAPI) each(ctx context.Context, do func(r oracleRegion) error) error {
	list, err := c.regions(ctx)
	if err != nil {
		return err
	}
	errs := make([]error, len(list))
	var wg sync.WaitGroup
	room := make(chan struct{}, 6)
	for i, r := range list {
		wg.Go(func() {
			room <- struct{}{}
			defer func() { <-room }()
			errs[i] = do(r)
		})
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

func (c *oracleAPI) domains(ctx context.Context, region string) ([]string, error) {
	list, err := oracleAll[struct{ Name string }](ctx, c.wire("identity", region, ""), "/availabilityDomains/", "compartmentId", c.tenancy)
	names := make([]string, len(list))
	for i, d := range list {
		names[i] = d.Name
	}
	slices.Sort(names) // people see them by number
	return names, err
}

func (c *oracleAPI) instances(ctx context.Context, region, compartment string) ([]oracleThing, error) {
	return oracleAll[oracleThing](ctx, c.wire("iaas", region, ""), "/instances/", "compartmentId", compartment)
}

func (c *oracleAPI) check(ctx context.Context) error {
	if _, err := c.regions(ctx); err != nil {
		return err
	}
	if _, err := c.instances(ctx, c.region, c.compartment); err != nil {
		return err
	}
	if _, err := oracleAll[oracleThing](ctx, c.wire("iaas", c.region, ""), "/vcns", "compartmentId", c.compartment); err != nil {
		return err
	}
	at, err := c.domains(ctx, c.region)
	if err != nil || len(at) == 0 {
		return err
	}
	_, err = c.room(ctx, c.region, at[0], oracleSizes("VM.Standard.A1.Flex")[:1])
	return err
}

// oracleFamily is a family of sizes. The parts are the numbers under which the price list has a core and a GB of memory.
type oracleFamily struct {
	shape, arch, core, memory string
	threads                   int   // what Oracle calls an OCPU is one core for apps on A1 and two everywhere else
	each                      []int // GB of memory for one OCPU
}

// oracleFamilies are the ones for general use that Oracle does not call previous. Those with Ax in their name, Optimized
// and DenseIO are made for special work. See https://docs.oracle.com/en-us/iaas/Content/Compute/References/computeshapes.htm.
var oracleFamilies = []oracleFamily{
	{oracleMicro, "amd64", "B91444", "", 2, nil},
	{"VM.Standard.A1.Flex", "arm64", "B93297", "B93298", 1, []int{6}},
	{"VM.Standard.A2.Flex", "arm64", "B109529", "B109530", 2, []int{4, 8}},
	{"VM.Standard.A4.Flex", "arm64", "B112145", "B112146", 2, []int{4, 8}},
	{"VM.Standard.E4.Flex", "amd64", "B93113", "B93114", 2, []int{4, 8}},
	{"VM.Standard.E5.Flex", "amd64", "B97384", "B97385", 2, []int{4, 8}},
	{"VM.Standard.E6.Flex", "amd64", "B111129", "B111130", 2, []int{4, 8}},
	{"VM.Standard3.Flex", "amd64", "B94176", "B94177", 2, []int{4, 8}},
}

// oracleSize is one of the sizes we make of a family. People could choose any number of cores there.
type oracleSize struct {
	oracleFamily
	ocpus, gigs int
}

func (s oracleSize) id() string {
	if s.shape == oracleMicro {
		return s.shape
	}
	return fmt.Sprintf("%s/%d/%d", s.shape, s.ocpus, s.gigs)
}

type oracleConfig struct {
	OCPUs  float64 `json:"ocpus"`
	Memory float64 `json:"memoryInGBs"`
}

// config is what a flexible size needs besides its name.
func (s oracleSize) config() *oracleConfig {
	if s.shape == oracleMicro {
		return nil
	}
	return &oracleConfig{float64(s.ocpus), float64(s.gigs)}
}

func oracleSizes(shape string) (out []oracleSize) {
	for _, f := range oracleFamilies {
		switch {
		case f.shape != shape:
		case shape == oracleMicro:
			out = append(out, oracleSize{f, 1, 1})
		default:
			for _, n := range []int{1, 2, 4, 8, 16} {
				for _, each := range f.each {
					out = append(out, oracleSize{f, n, n * each})
				}
			}
		}
	}
	return out
}

// room asks which of these sizes can be had at a place right now.
func (c *oracleAPI) room(ctx context.Context, region, domain string, sizes []oracleSize) (map[string]bool, error) {
	out := map[string]bool{}
	for some := range slices.Chunk(sizes, 10) { // no limit is documented, so we ask for ten at a time
		if err := c.ask(ctx, region, domain, some, out); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (c *oracleAPI) ask(ctx context.Context, region, domain string, sizes []oracleSize, out map[string]bool) error {
	type ask struct {
		Shape  string        `json:"instanceShape"`
		Config *oracleConfig `json:"instanceShapeConfig,omitempty"`
		Status string        `json:"availabilityStatus,omitempty"`
	}
	in := struct {
		Compartment string `json:"compartmentId"` // always the root, says the documentation
		Domain      string `json:"availabilityDomain"`
		Asks        []ask  `json:"shapeAvailabilities"`
	}{Compartment: c.tenancy, Domain: domain}
	for _, s := range sizes {
		in.Asks = append(in.Asks, ask{Shape: s.shape, Config: s.config()})
	}
	var said struct {
		Answers []ask `json:"shapeAvailabilities"`
	}
	if err := c.wire("iaas", region, "").do(ctx, http.MethodPost, "/computeCapacityReports", nil, in, &said); err != nil {
		return err
	}
	for _, a := range said.Answers {
		for _, s := range sizes {
			if f := s.config(); a.Status == "AVAILABLE" && a.Shape == s.shape && (f == nil || a.Config != nil && *a.Config == *f) {
				out[s.id()] = true
			}
		}
	}
	return nil
}

// prices reads the price list: US dollars by the number of the part. Where the first units are free, it is the price of
// those that follow, because other servers of the account may have used up the free ones.
func (c *oracleAPI) prices(ctx context.Context) (map[string]*big.Rat, error) {
	w := &wire{name: oracleName, base: c.base, http: c.http}
	if w.base == oracle.Base {
		w.base = oracleCosts
	}
	type local []struct {
		Currency string `json:"currencyCode"`
		Prices   []struct {
			Model string      `json:"model"`
			Value json.Number `json:"value"`
			From  json.Number `json:"rangeMin"`
		} `json:"prices"`
	}
	var list struct {
		Items []struct {
			Part   string `json:"partNumber"`
			Prices local  `json:"prices"`                    // the name in the documentation
			Local  local  `json:"currencyCodeLocalizations"` // and the one in the real answers, seen in December 2026
		} `json:"items"`
	}
	if err := w.do(ctx, http.MethodGet, "/pls/apex/cetools/api/v1/products/", url.Values{"currencyCode": {"USD"}}, nil, &list); err != nil {
		return nil, err
	}
	out := map[string]*big.Rat{}
	for _, i := range list.Items {
		last := -1.0
		for _, l := range append(i.Prices, i.Local...) {
			for _, p := range l.Prices {
				from, _ := p.From.Float64() // none = 0
				if usd, ok := new(big.Rat).SetString(p.Value.String()); ok && l.Currency == "USD" && p.Model == "PAY_AS_YOU_GO" && from > last {
					out[i.Part], last = usd, from
				}
			}
		}
	}
	return out, nil
}

// price adds up a server and its disk, false when a part of it has no price.
func (s oracleSize) price(parts map[string]*big.Rat) (Price, bool) {
	month := new(big.Rat)
	for _, p := range []struct {
		part string
		n    int64
	}{{s.core, int64(s.ocpus) * 730}, {s.memory, int64(s.gigs) * 730}, {"B91961", oracleDisk}, {"B91962", oracleDisk * oracleSpeed}} {
		if p.part == "" {
			continue
		}
		if parts[p.part] == nil {
			return Price{}, false
		}
		month.Add(month, new(big.Rat).Mul(parts[p.part], big.NewRat(p.n, 1)))
	}
	return Price{Month: month.FloatString(2), Hour: new(big.Rat).Quo(month, big.NewRat(730, 1)).FloatString(4)}, true
}

// oracleImage is how Oracle names its own images. The small ones, which say Minimal, lack too much.
var oracleImage = lazyre.New(`^Canonical-Ubuntu-[0-9.]+(-aarch64)?-[0-9.]+-[0-9]+$`)

// images lists the systems Oracle offers in a region, the newest first, without those people made in their account.
// Debian is not among them.
func (c *oracleAPI) images(ctx context.Context, region string, more ...string) ([]oracleThing, error) {
	list, err := oracleAll[oracleThing](ctx, c.wire("iaas", region, ""), "/images", append([]string{"compartmentId", c.compartment, "operatingSystem", "Canonical Ubuntu",
		"lifecycleState", "AVAILABLE", "sortBy", "TIMECREATED", "sortOrder", "DESC"}, more...)...)
	return slices.DeleteFunc(list, func(i oracleThing) bool {
		return i.Compartment == c.compartment || !oracleImage.MatchString(i.Name) || systemID("ubuntu", i.System) == ""
	}), err
}

func (c *oracleAPI) offers(ctx context.Context) (Offers, error) {
	out := Offers{Currency: "USD"}
	parts, err := c.prices(ctx)
	if err != nil {
		return out, err
	}
	sizes, systems, regions := map[string]*Size{}, map[string]int{}, 0
	var lock sync.Mutex
	err = c.each(ctx, func(r oracleRegion) error {
		images, err := c.images(ctx, r.Name)
		if err != nil {
			return err
		}
		domains, err := c.domains(ctx, r.Name)
		if err != nil {
			return err
		}
		has := map[string]bool{} // by the system and whether it is for Arm
		for _, i := range images {
			has[systemID("ubuntu", i.System)+strconv.FormatBool(strings.Contains(i.Name, "aarch64"))] = true
		}
		lock.Lock()
		regions++
		for name := range has {
			if system, ok := strings.CutSuffix(name, "true"); ok && has[system+"false"] {
				systems[system]++
			}
		}
		lock.Unlock()
		for n, domain := range domains {
			shapes, err := oracleAll[struct{ Shape string }](ctx, c.wire("iaas", r.Name, ""), "/shapes", "compartmentId", c.compartment, "availabilityDomain", domain)
			if err != nil {
				return err
			}
			var asks []oracleSize
			for _, s := range shapes {
				if s.Shape != oracleMicro || r.Home { // it is free, and nowhere else
					asks = append(asks, oracleSizes(s.Shape)...)
				}
			}
			if len(asks) == 0 {
				continue
			}
			room, err := c.room(ctx, r.Name, domain, asks)
			if err != nil {
				return err
			}
			place := Place{ID: r.Name + "/" + domain, Name: r.Name}
			if at := oracleCities[r.Name]; at != "" {
				place.Country, place.Name = at[:2], at[3:]
			}
			if len(domains) > 1 {
				place.Name += " " + strconv.Itoa(n+1)
			}
			lock.Lock()
			out.Places = append(out.Places, place)
			for _, a := range asks {
				price, ok := a.price(parts)
				if !ok || !room[a.id()] {
					continue
				}
				if sizes[a.id()] == nil {
					sizes[a.id()] = &Size{ID: a.id(), Name: a.shape, Cores: a.ocpus * a.threads, Memory: int64(a.gigs) * gb, Disk: oracleDisk * gb,
						Arch: a.arch, Own: a.shape != oracleMicro, Prices: map[string]Price{}}
				}
				sizes[a.id()].Prices[place.ID] = price
			}
			lock.Unlock()
		}
		return nil
	})
	for id, n := range systems {
		if n == regions {
			out.Systems = append(out.Systems, System{ID: id, Name: systemName(id)})
		}
	}
	for _, s := range sizes {
		out.Sizes = append(out.Sizes, *s)
	}
	slices.SortFunc(out.Sizes, func(a, b Size) int { return strings.Compare(a.ID, b.ID) })
	return out, err
}

// oracleCities are the regions of https://docs.oracle.com/en-us/iaas/Content/General/Concepts/regions.htm.
var oracleCities = map[string]string{
	"af-casablanca-1": "MA Casablanca", "af-johannesburg-1": "ZA Johannesburg", "ap-batam-1": "ID Batam", "ap-chuncheon-1": "KR Chuncheon",
	"ap-hyderabad-1": "IN Hyderabad", "ap-kulai-2": "MY Kulai", "ap-melbourne-1": "AU Melbourne", "ap-mumbai-1": "IN Mumbai",
	"ap-osaka-1": "JP Osaka", "ap-seoul-1": "KR Seoul", "ap-singapore-1": "SG Singapore", "ap-singapore-2": "SG Singapore West",
	"ap-sydney-1": "AU Sydney", "ap-tokyo-1": "JP Tokyo", "ca-montreal-1": "CA Montreal", "ca-toronto-1": "CA Toronto",
	"eu-amsterdam-1": "NL Amsterdam", "eu-frankfurt-1": "DE Frankfurt", "eu-madrid-1": "ES Madrid", "eu-madrid-3": "ES Madrid (eu-madrid-3)",
	"eu-marseille-1": "FR Marseille", "eu-milan-1": "IT Milan", "eu-paris-1": "FR Paris", "eu-stockholm-1": "SE Stockholm",
	"eu-turin-1": "IT Turin", "eu-zurich-1": "CH Zurich", "il-jerusalem-1": "IL Jerusalem", "me-abudhabi-1": "AE Abu Dhabi",
	"me-dubai-1": "AE Dubai", "me-jeddah-1": "SA Jeddah", "me-riyadh-1": "SA Riyadh", "mx-monterrey-1": "MX Monterrey",
	"mx-queretaro-1": "MX Queretaro", "sa-bogota-1": "CO Bogota", "sa-santiago-1": "CL Santiago", "sa-saopaulo-1": "BR Sao Paulo",
	"sa-valparaiso-1": "CL Valparaiso", "sa-vinhedo-1": "BR Vinhedo", "uk-cardiff-1": "GB Newport", "uk-london-1": "GB London",
	"us-ashburn-1": "US Ashburn", "us-chicago-1": "US Chicago", "us-phoenix-1": "US Phoenix", "us-sanjose-1": "US San Jose",
}

// oraclePorts opens the ports inside the server too, also for after a restart: the images of Oracle let nobody in but
// SSH. UFW must not be used there, says https://docs.oracle.com/en-us/iaas/Content/Compute/References/images.htm.
const oraclePorts = `#!/bin/sh
for port in 80 443; do
  iptables -C INPUT -p tcp --dport $port -j ACCEPT 2>/dev/null || iptables -I INPUT -p tcp --dport $port -j ACCEPT
done
netfilter-persistent save || iptables-save > /etc/iptables/rules.v4
`

// oracleStart puts our script and the given one side by side, as cloud-init wants several of them. The given one
// arrives as it is, whatever it is written in, and runs even when ours fails.
func oracleStart(script string) string {
	mail := "Content-Type: multipart/mixed; boundary=\"gocker\"\nMIME-Version: 1.0\n\n"
	for _, s := range []string{oraclePorts, script} {
		mail += "--gocker\nContent-Type: text/x-shellscript; charset=\"utf-8\"\nMIME-Version: 1.0\nContent-Transfer-Encoding: base64\n\n" + base64.StdEncoding.EncodeToString([]byte(s)) + "\n"
	}
	return base64.StdEncoding.EncodeToString([]byte(mail + "--gocker--\n"))
}

// oracleTurn lets one order at a time touch the shared networks, so that none is made twice or goes while a server is
// on its way into it.
var oracleTurn sync.Mutex

func (c *oracleAPI) create(ctx context.Context, w wish) (machine, error) {
	region, domain, _ := strings.Cut(w.Place, "/")
	shape, _, _ := strings.Cut(w.Size, "/")
	sizes := oracleSizes(shape)
	at := slices.IndexFunc(sizes, func(s oracleSize) bool { return s.id() == w.Size })
	if at < 0 || domain == "" {
		return machine{}, errSoldOut(oracleName)
	}
	images, err := c.images(ctx, region, "shape", shape, "operatingSystemVersion", strings.TrimPrefix(w.System, "ubuntu-"))
	if err != nil {
		return machine{}, err
	}
	if len(images) == 0 {
		return machine{}, core.Conflict("no_system", core.Tf("Oracle Cloud has no %s for this size. Choose another system.", "Oracle Cloud'da bu boyut için %s yok. Başka bir sistem seçin.", systemName(w.System)))
	}
	oracleTurn.Lock()
	defer oracleTurn.Unlock()
	subnet, err := c.net(ctx, region)
	if err != nil {
		return machine{}, err
	}
	in := map[string]any{
		"availabilityDomain": domain, "compartmentId": c.compartment, "displayName": w.Name, "shape": shape,
		"sourceDetails":     map[string]any{"sourceType": "image", "imageId": images[0].ID, "bootVolumeSizeInGBs": oracleDisk, "bootVolumeVpusPerGB": oracleSpeed},
		"createVnicDetails": map[string]any{"subnetId": subnet, "assignPublicIp": true},
		"metadata":          map[string]string{"ssh_authorized_keys": w.Key, "user_data": oracleStart(w.Script)},
		"freeformTags":      map[string]string{oracleTag: w.Mark},
	}
	if f := sizes[at].config(); f != nil {
		in["shapeConfig"] = f
	}
	var made oracleThing
	if err := c.wire("iaas", region, w.Mark).do(ctx, http.MethodPost, "/instances/", nil, in, &made); err != nil {
		return machine{}, err
	}
	return machine{ID: oracleID(region, c.compartment, made.ID)}, nil
}

// oracleID holds the compartment too, because the one in the key may be another later.
func oracleID(region, compartment, id string) string { return region + "/" + compartment + "/" + id }

func (c *oracleAPI) nets(ctx context.Context, region, compartment string) ([]oracleThing, error) {
	return c.inside(ctx, region, "/vcns", "compartmentId", compartment)
}

// inside lists what is ours and still there.
func (c *oracleAPI) inside(ctx context.Context, region, path string, pairs ...string) ([]oracleThing, error) {
	list, err := oracleAll[oracleThing](ctx, c.wire("iaas", region, ""), path, pairs...)
	return slices.DeleteFunc(list, func(t oracleThing) bool {
		return t.Tags[oracleTag] != oracleNet || t.State == "TERMINATING" || t.State == "TERMINATED"
	}), err
}

// net returns the subnet for our servers in a region, and makes it when there is none. All of them share one network,
// because accounts without a paid plan may have only two. It costs nothing. The subnet is made last: where it exists,
// the rest is complete.
func (c *oracleAPI) net(ctx context.Context, region string) (string, error) {
	w, tags := c.wire("iaas", region, ""), map[string]string{oracleTag: oracleNet}
	nets, err := c.nets(ctx, region, c.compartment)
	if err != nil {
		return "", err
	}
	if len(nets) == 0 {
		nets = make([]oracleThing, 1)
		if err := w.do(ctx, http.MethodPost, "/vcns", nil, map[string]any{"compartmentId": c.compartment, "cidrBlocks": []string{"10.77.0.0/16"}, "displayName": "gocker", "freeformTags": tags}, &nets[0]); err != nil {
			return "", err
		}
	}
	in := []string{"compartmentId", c.compartment, "vcnId", nets[0].ID}
	subnets, err := c.inside(ctx, region, "/subnets", in...)
	if err != nil {
		return "", err
	}
	if len(subnets) == 0 {
		if err := c.ready(ctx, w, "/vcns/"+nets[0].ID); err != nil {
			return "", err
		}
		gates, err := c.inside(ctx, region, "/internetGateways", in...)
		if err != nil {
			return "", err
		}
		if len(gates) == 0 {
			gates = make([]oracleThing, 1)
			if err := w.do(ctx, http.MethodPost, "/internetGateways", nil, map[string]any{"compartmentId": c.compartment, "vcnId": nets[0].ID, "isEnabled": true, "displayName": "gocker", "freeformTags": tags}, &gates[0]); err != nil {
				return "", err
			}
		}
		if err := c.ready(ctx, w, "/internetGateways/"+gates[0].ID); err != nil {
			return "", err
		}
		type m = map[string]any
		routes := m{"routeRules": []m{{"destination": "0.0.0.0/0", "destinationType": "CIDR_BLOCK", "networkEntityId": gates[0].ID}}}
		if err := w.do(ctx, http.MethodPut, "/routeTables/"+nets[0].Routes, nil, routes, nil); err != nil {
			return "", err
		}
		// Besides the three ports it is the message that a packet was too big, without which connections hang.
		let := []m{{"protocol": "1", "source": "0.0.0.0/0", "icmpOptions": m{"type": 3, "code": 4}}}
		for _, port := range []int{22, 80, 443} {
			let = append(let, m{"protocol": "6", "source": "0.0.0.0/0", "tcpOptions": m{"destinationPortRange": m{"min": port, "max": port}}})
		}
		rules := m{"ingressSecurityRules": let, "egressSecurityRules": []m{{"protocol": "all", "destination": "0.0.0.0/0"}}}
		if err := w.do(ctx, http.MethodPut, "/securityLists/"+nets[0].Rules, nil, rules, nil); err != nil {
			return "", err
		}
		subnets = make([]oracleThing, 1)
		if err := w.do(ctx, http.MethodPost, "/subnets", nil, m{"compartmentId": c.compartment, "vcnId": nets[0].ID, "cidrBlock": "10.77.0.0/20", "displayName": "gocker", "freeformTags": tags}, &subnets[0]); err != nil {
			return "", err
		}
	}
	return subnets[0].ID, c.ready(ctx, w, "/subnets/"+subnets[0].ID)
}

func (c *oracleAPI) ready(ctx context.Context, w *wire, path string) error {
	return until(ctx, func() (bool, error) {
		var t oracleThing
		err := w.do(ctx, http.MethodGet, path, nil, nil, &t)
		return t.State == "AVAILABLE", err
	})
}

// unnet takes the shared network away when none of our servers in the region is left. It costs nothing, so whatever
// goes wrong here is no reason to say that the server is still there: the next order finishes or uses what is left.
func (c *oracleAPI) unnet(ctx context.Context, region, compartment string) {
	oracleTurn.Lock()
	defer oracleTurn.Unlock()
	servers, err := c.instances(ctx, region, compartment)
	if err != nil || slices.ContainsFunc(servers, func(i oracleThing) bool { return i.Tags[oracleTag] != "" && i.State != "TERMINATED" }) {
		return
	}
	nets, err := c.nets(ctx, region, compartment)
	if err != nil {
		return
	}
	for _, n := range nets {
		in := []string{"compartmentId", compartment, "vcnId", n.ID}
		subnets, err := oracleAll[oracleThing](ctx, c.wire("iaas", region, ""), "/subnets", in...)
		if err != nil || slices.ContainsFunc(subnets, func(s oracleThing) bool { return s.Tags[oracleTag] != oracleNet && s.State != "TERMINATED" }) {
			return // people built something of their own on it, which needs the way to the internet
		}
		for _, s := range subnets {
			if c.drop(ctx, region, "/subnets/"+s.ID) != nil {
				return // something else lives there
			}
		}
		w := c.wire("iaas", region, "")
		if w.do(ctx, http.MethodPut, "/routeTables/"+n.Routes, nil, map[string]any{"routeRules": []any{}}, nil) != nil {
			return
		}
		gates, err := c.inside(ctx, region, "/internetGateways", in...)
		if err != nil {
			return
		}
		for _, g := range gates {
			if c.drop(ctx, region, "/internetGateways/"+g.ID) != nil {
				return
			}
		}
		if c.drop(ctx, region, "/vcns/"+n.ID) != nil {
			return
		}
	}
}

// drop deletes something and waits until it is gone. Right after a server went, Oracle may still count it for a moment.
func (c *oracleAPI) drop(ctx context.Context, region, path string) error {
	w, no := c.wire("iaas", region, ""), 0
	return until(ctx, func() (bool, error) {
		var t oracleThing
		err := w.do(ctx, http.MethodGet, path, nil, nil, &t)
		if refused(err).Status == http.StatusNotFound || t.State == "TERMINATED" {
			return true, nil
		}
		if err != nil || t.State == "TERMINATING" {
			return false, err
		}
		if err = w.do(ctx, http.MethodDelete, path, nil, nil, nil); refused(err).Status == http.StatusConflict && no < 10 {
			no++
			return false, nil
		}
		return false, err
	})
}

func (c *oracleAPI) find(ctx context.Context, mark string) (out []machine, err error) {
	var lock sync.Mutex
	err = c.each(ctx, func(r oracleRegion) error {
		list, err := c.instances(ctx, r.Name, c.compartment)
		if err != nil {
			return err
		}
		for _, i := range list {
			if i.Tags[oracleTag] != mark || i.State == "TERMINATED" {
				continue
			}
			m, err := c.machine(ctx, r.Name, c.compartment, i)
			if err != nil {
				return err
			}
			lock.Lock()
			out = append(out, m)
			lock.Unlock()
		}
		return nil
	})
	return out, err
}

// machine asks for the address too, which Oracle keeps at the connection to the network.
func (c *oracleAPI) machine(ctx context.Context, region, compartment string, i oracleThing) (machine, error) {
	m := machine{ID: oracleID(region, compartment, i.ID), Running: i.State == "RUNNING"}
	if i.State == "TERMINATING" {
		return m, nil // its connection may be gone already
	}
	w := c.wire("iaas", region, "")
	links, err := oracleAll[oracleThing](ctx, w, "/vnicAttachments/", "compartmentId", compartment, "instanceId", i.ID)
	if err != nil {
		return m, err
	}
	for _, l := range links {
		if l.State != "ATTACHED" || l.VnicID == "" {
			continue
		}
		var v struct {
			oracleThing
			Primary bool `json:"isPrimary"`
		}
		if err := w.do(ctx, http.MethodGet, "/vnics/"+l.VnicID, nil, nil, &v); err != nil {
			return m, err
		}
		if v.Primary {
			m.Address = v.Address
		}
	}
	return m, nil
}

// server asks for one server. Oracle gives the same answer for one that is gone and for one the key may not see. So
// it counts as gone only when the key may see the servers there.
func (c *oracleAPI) server(ctx context.Context, region, compartment, id string) (i oracleThing, err error) {
	err = c.wire("iaas", region, "").do(ctx, http.MethodGet, "/instances/"+id, nil, nil, &i)
	if refused(err).Status == http.StatusNotFound {
		if _, err = c.instances(ctx, region, compartment); err == nil {
			err = errGone
		}
	}
	return i, err
}

func oracleParts(id string) (region, compartment, server string) {
	region, rest, _ := strings.Cut(id, "/")
	compartment, server, _ = strings.Cut(rest, "/")
	return region, compartment, server
}

func (c *oracleAPI) look(ctx context.Context, id string) (machine, error) {
	region, compartment, server := oracleParts(id)
	i, err := c.server(ctx, region, compartment, server)
	if err != nil {
		return machine{}, err
	}
	if i.State == "TERMINATED" { // it stays in the list for hours
		return machine{}, errGone
	}
	c.claim(ctx, region, compartment, i)
	return c.machine(ctx, region, compartment, i)
}

// claim writes on the system disk whose it is. When somebody deletes the server at Oracle, its disk stays there unless
// they say otherwise, and Oracle soon forgets the server: nothing else would tell then that the disk was ours. Its own
// ID stands there too, because a copy may take over the tags. No order fails for this, as remove asks Oracle to delete
// the disk together with the server.
func (c *oracleAPI) claim(ctx context.Context, region, compartment string, i oracleThing) {
	w := c.wire("iaas", region, "")
	links, _ := oracleAll[oracleThing](ctx, w, "/bootVolumeAttachments/", "compartmentId", compartment, "availabilityDomain", i.AvailabilityDomain, "instanceId", i.ID)
	for _, l := range links {
		var disk oracleThing
		path := "/bootVolumes/" + l.BootVolumeID
		if l.State != "ATTACHED" || w.do(ctx, http.MethodGet, path, nil, nil, &disk) != nil || disk.Tags[oracleOwn] == disk.ID {
			continue
		}
		tags := map[string]string{}
		maps.Copy(tags, disk.Tags)
		tags[oracleTag], tags[oracleOwn] = i.ID, disk.ID
		_ = w.do(ctx, http.MethodPut, path, nil, map[string]any{"freeformTags": tags}, nil)
	}
}

func (c *oracleAPI) remove(ctx context.Context, id string) error {
	region, compartment, server := oracleParts(id)
	err := until(ctx, func() (bool, error) {
		i, err := c.server(ctx, region, compartment, server)
		if err == errGone || i.State == "TERMINATED" {
			return true, nil
		}
		if err != nil || i.State == "TERMINATING" {
			return false, err
		}
		err = c.wire("iaas", region, "").do(ctx, http.MethodDelete, "/instances/"+server, url.Values{"preserveBootVolume": {"false"}}, nil, nil)
		if refused(err).Status == http.StatusConflict { // one that is just being made cannot be deleted for a moment
			err = nil
		}
		return false, err
	})
	if err == nil {
		err = c.disks(ctx, region, compartment, server)
	}
	if err == nil {
		c.unnet(ctx, region, compartment)
	}
	return err
}

// disks deletes the system disk that outlived its server. It stays when another server uses it by now. When it is still
// in its own, that one was only moved to where the key does not see it, and the refusal of Oracle says so.
func (c *oracleAPI) disks(ctx context.Context, region, compartment, server string) error {
	domains, err := c.domains(ctx, region)
	if err != nil {
		return err
	}
	w := c.wire("iaas", region, "")
	for _, domain := range domains {
		at := []string{"compartmentId", compartment, "availabilityDomain", domain}
		disks, err := oracleAll[oracleThing](ctx, w, "/bootVolumes", at...)
		if err != nil {
			return err
		}
		for _, d := range disks {
			if d.Tags[oracleTag] != server || d.Tags[oracleOwn] != d.ID || d.State == "TERMINATED" {
				continue
			}
			boots, err := oracleAll[oracleThing](ctx, w, "/bootVolumeAttachments/", append(at, "bootVolumeId", d.ID)...)
			if err != nil {
				return err
			}
			holds, err := oracleAll[oracleThing](ctx, w, "/volumeAttachments/", append(at, "volumeId", d.ID)...)
			if err != nil {
				return err
			}
			if slices.ContainsFunc(append(boots, holds...), func(l oracleThing) bool { return l.InstanceID != server && l.State != "DETACHED" }) {
				continue
			}
			if err := c.drop(ctx, region, "/bootVolumes/"+d.ID); err != nil {
				return err
			}
		}
	}
	return nil
}
