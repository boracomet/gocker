package rent

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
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
	azureName = "Microsoft Azure"
	azureBase = "https://management.azure.com"
)

// These steps belong to every key.
var (
	azureStepApp          = core.T("Under App registrations choose New registration, type a name such as Gocker and choose Register. Copy the Application (client) ID and the Directory (tenant) ID from the page that opens.", "App registrations altında New registration'ı seçin, Gocker gibi bir ad yazın ve Register'ı seçin. Açılan sayfadan Application (client) ID ile Directory (tenant) ID değerlerini kopyalayın.")
	azureStepSecret       = core.T("Open Certificates & secrets there, then Client secrets, New client secret and Add. Copy the text in the column Value right away: it is shown only once. The secret ends on the day you choose, and you need a new one then.", "Orada Certificates & secrets'ı, ardından Client secrets, New client secret ve Add'i seçin. Value sütunundaki metni hemen kopyalayın: yalnızca bir kez gösterilir. Parola seçtiğiniz gün sona erer, o zaman yenisi gerekir.")
	azureStepSubscription = core.T("Search for Subscriptions at the top, open the one that should pay for the servers or that holds your domains, and copy its Subscription ID. A subscription of its own keeps this key away from everything else you have at Azure.", "Üstteki arama kutusunda Subscriptions'ı arayın, sunucuların ücretini ödeyecek ya da alan adlarınızın bulunduğu aboneliği açın ve Subscription ID değerini kopyalayın. Ayrı bir abonelik, bu anahtarı Azure'daki diğer her şeyinizden uzak tutar.")
)

var azureKind = &kind{
	ID:   "azure",
	Name: azureName,
	Fields: []Field{
		{ID: "tenant", Label: core.T("Directory (tenant) ID", "Dizin (kiracı) kimliği"), Help: core.T("Shown on the overview page of the app you registered.", "Kaydettiğiniz uygulamanın genel bakış sayfasında yazar."), Example: "aaaabbbb-0000-cccc-1111-dddd2222eeee"},
		{ID: "client", Label: core.T("Application (client) ID", "Uygulama (istemci) kimliği"), Help: core.T("Shown on the same page.", "Aynı sayfada yazar."), Example: "00001111-aaaa-2222-bbbb-3333cccc4444"},
		{ID: "secret", Label: core.T("Client secret", "İstemci parolası"), Help: core.T("The text in the column Value, not the one in the column Secret ID.", "Value sütunundaki metin, Secret ID sütunundaki değil."), Secret: true},
		{ID: "subscription", Label: core.T("Subscription ID", "Abonelik kimliği"), Help: core.T("Shown on the page of your subscription.", "Aboneliğinizin sayfasında yazar."), Example: "11112222-3333-4444-5555-666677778888"},
	},
	Make: "https://portal.azure.com/#view/Microsoft_AAD_RegisteredApps/ApplicationsListBlade",
	Steps: []core.Text{
		azureStepApp, azureStepSecret, azureStepSubscription,
		core.T(`There choose Access control (IAM), Add, Add custom role. Type a name such as Gocker servers. On the tab JSON choose Edit, write "actions": ["Microsoft.Resources/*", "Microsoft.Compute/*", "Microsoft.Network/*"] in place of the empty actions, then choose Save, Review + create and Create.`, `Orada Access control (IAM), Add, Add custom role'ü seçin. Gocker servers gibi bir ad yazın. JSON sekmesinde Edit'i seçin, boş actions yerine "actions": ["Microsoft.Resources/*", "Microsoft.Compute/*", "Microsoft.Network/*"] yazın, sonra Save, Review + create ve Create'i seçin.`),
		core.T("Choose Add, Add role assignment, then the role you just made, and Next. With Select members look for the name of your app, choose it and Select, then choose Review + assign. It can take a few minutes until this works.", "Add, Add role assignment'ı, ardından az önce oluşturduğunuz rolü ve Next'i seçin. Select members ile uygulamanızın adını arayın, onu ve Select'i seçin, sonra Review + assign'ı seçin. Bunun geçerli olması birkaç dakika sürebilir."),
	},
	Note: core.T("These are Microsoft's public prices in US dollars, with the disk and the address. Your contract or your currency may lead to another amount. Traffic to the internet beyond the free amount of each month and the reads and writes of the disk come on top. Every server gets a resource group of its own. Deleting the server deletes that group with everything in it, so put nothing else there. When Gocker sees something there that is not part of the server, it deletes nothing. Backups you switch on at Azure yourself stay after that and go on costing money.", "Bunlar Microsoft'un ABD doları cinsinden genel fiyatlarıdır, disk ve adres dahildir. Sözleşmeniz ya da para biriminiz nedeniyle tutar farklı olabilir. Her ayın ücretsiz miktarını aşan internet trafiği ile diskteki okuma ve yazmalar ayrıca ücretlendirilir. Her sunucu kendi kaynak grubunu alır. Sunucuyu silmek o grubu içindeki her şeyle birlikte siler, bu yüzden oraya başka bir şey koymayın. Gocker orada sunucuya ait olmayan bir şey görürse hiçbir şeyi silmez. Azure'da kendiniz açtığınız yedekler bundan sonra da kalır ve ücretlendirilmeye devam eder."),
	Net:  true,
	Base: azureBase,
	open: openAzure,

	names:  azureNames,
	NSteps: []core.Text{azureStepApp, azureStepSecret, azureStepSubscription, azureNamesStepRole, azureNamesStepAssign},
	NNote:  azureNamesNote,
}

const (
	azureResources = "2025-04-01" // the versions of the APIs
	azureAccount   = "2022-12-01"
	azureSkus      = "2021-07-01"
	azureCompute   = "2025-04-01"
	azureNetwork   = "2024-05-01"

	azureDisk = 64 // GB. A disk is billed as the next larger step, and this is the step E6
	azureTag  = "gocker"
)

// azure is one subscription. Every server has a resource group of its own, and the group, the deployment in it and all
// it holds are named after the mark. So the mark finds a server without a search, a second order with it makes no second
// server, and deleting the group leaves nothing behind.
type azure struct {
	key                key
	arm, login, prices wire

	mu    sync.Mutex
	token string
	until time.Time
}

func openAzure(k key, base string, c *http.Client) (company, error) {
	a := &azure{key: key{}}
	for id, v := range k {
		a.key[id] = strings.TrimSpace(v)
	}
	login, prices := "https://login.microsoftonline.com", "https://prices.azure.com"
	if base != azureBase {
		login, prices = base, base
	}
	a.arm = wire{name: azureName, base: base, http: c, sign: a.sign, words: azureWords, means: azureMeans}
	a.login = wire{name: azureName, base: login, http: c, sign: a.form, words: azureLoginWords, means: azureLoginMeans}
	a.prices = wire{name: azureName, base: prices, http: c, words: azureWords}
	return a, nil
}

// form fills the request for a token. That one wants a form, not JSON.
func (a *azure) form(r *http.Request, _ []byte) error {
	form := url.Values{"grant_type": {"client_credentials"}, "client_id": {a.key["client"]}, "client_secret": {a.key["secret"]}, "scope": {azureBase + "/.default"}}.Encode()
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.ContentLength = int64(len(form))
	r.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader(form)), nil }
	r.Body, _ = r.GetBody()
	return nil
}

func (a *azure) sign(r *http.Request, body []byte) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if time.Now().After(a.until) {
		var got struct {
			Token string `json:"access_token"`
			Lasts int    `json:"expires_in"`
		}
		if err := a.login.do(r.Context(), http.MethodPost, "/"+url.PathEscape(a.key["tenant"])+"/oauth2/v2.0/token", nil, nil, &got); err != nil {
			return err
		}
		a.token, a.until = got.Token, time.Now().Add(time.Duration(got.Lasts)*time.Second-5*time.Minute)
	}
	return bearer(a.token)(r, body)
}

func (a *azure) sub() string { return "/subscriptions/" + url.PathEscape(a.key["subscription"]) }

func (a *azure) group(id string) string { return a.sub() + "/resourceGroups/" + url.PathEscape(id) }

func (a *azure) deployment(id string) string {
	return a.group(id) + "/providers/Microsoft.Resources/deployments/server"
}

// part is the address of one thing in the group of a server, which is also its ID.
func (a *azure) part(id, kind string) string {
	return a.group(id) + "/providers/" + kind + "/" + url.PathEscape(id)
}

func (a *azure) do(ctx context.Context, method, path, version string, in, out any) error {
	return a.arm.do(ctx, method, path, url.Values{"api-version": {version}}, in, out)
}

// azurePages reads a list to its end. The next page is asked at the address we know, wherever the answer points.
func azurePages[T any](ctx context.Context, w *wire, path string, q url.Values, each func(T)) error {
	for {
		var page struct {
			Value, Items           []T
			NextLink, NextPageLink string
		}
		// The prices are public and shared with everybody, and often refused for a few seconds.
		for try := 0; ; try++ {
			err := w.do(ctx, http.MethodGet, path, q, nil, &page)
			if err == nil {
				break
			}
			if refused(err).Status != http.StatusTooManyRequests || try == 12 {
				return err
			}
			select {
			case <-ctx.Done():
				return err
			case <-time.After(2 * pause):
			}
		}
		for _, x := range append(page.Value, page.Items...) {
			each(x)
		}
		next, err := url.Parse(page.NextLink + page.NextPageLink)
		if err != nil || next.RawQuery == "" {
			return err
		}
		path, q = next.EscapedPath(), next.Query()
	}
}

func (a *azure) check(ctx context.Context) error {
	var got struct{ State string }
	if err := a.do(ctx, http.MethodGet, a.sub(), azureAccount, nil, &got); err != nil {
		return err
	}
	if got.State != "Enabled" && got.State != "PastDue" {
		return errUnpaid(azureName)
	}
	// A new subscription knows neither servers nor networks until somebody registers them. That costs nothing, does no
	// harm a second time, and whoever may only look is refused here.
	for _, what := range []string{"Microsoft.Compute", "Microsoft.Network"} {
		if err := a.do(ctx, http.MethodPost, a.sub()+"/providers/"+what+"/register", azureResources, nil, nil); err != nil {
			return err
		}
	}
	return nil
}

// azureSizes are the sizes we show: general purpose, in the series B (shared cores) of version 2 and D of version 5 and
// 6, with processors of Intel, AMD (a) or Arm (p). Older versions, sizes with a local disk (d), and the families for
// databases, graphics and secret computing are left out.
var azureSizes = lazyre.New(`^Standard_(B\d+[ap]?[lt]?s_v2|D\d+[ap]?s_v[56])$`)

// azurePriceLists asks for exactly these. In one question they are too much for the API.
var azurePriceLists = []string{
	"priceType eq 'Consumption' and (meterName eq 'Standard IPv4 Static Public IP' or (productName eq 'Standard SSD Managed Disks' and meterName eq 'E6 LRS Disk') or (endswith(meterName,'v2') and (" + azureSeries("Bsv2", "Basv2", "Bpsv2") + ")))",
	"priceType eq 'Consumption' and (endswith(meterName,'v5') or endswith(meterName,'v6')) and (" + azureSeries("Dsv5", "Dasv5", "Dpsv5", "Dsv6", "Dasv6", "Dpsv6") + ")",
}

func azureSeries(names ...string) string {
	for i, n := range names {
		names[i] = "productName eq 'Virtual Machines " + n + " Series'"
	}
	return strings.Join(names, " or ")
}

// azureArch tells the processor from the name: a p among the small letters means Arm.
func azureArch(size string) string {
	if strings.Contains(size, "p") {
		return "arm64"
	}
	return "amd64"
}

// costs returns the prices by region, then by size, or by the name of the meter for the disk and the address.
func (a *azure) costs(ctx context.Context) (map[string]map[string]float64, error) {
	type price struct {
		ArmRegionName, ArmSkuName, MeterName, EffectiveStartDate string
		RetailPrice, TierMinimumUnits                            float64
	}
	out, now := map[string]map[string]float64{}, time.Now().UTC().Format(time.RFC3339)
	for _, filter := range azurePriceLists {
		err := azurePages(ctx, &a.prices, "/api/retail/prices", url.Values{"api-version": {"2023-01-01-preview"}, "$filter": {filter}}, func(p price) {
			if p.EffectiveStartDate > now || p.TierMinimumUnits > 0 {
				return
			}
			if out[p.ArmRegionName] == nil {
				out[p.ArmRegionName] = map[string]float64{}
			}
			what := p.ArmSkuName
			if !strings.HasPrefix(what, "Standard_") {
				what = p.MeterName
			}
			out[p.ArmRegionName][what] = p.RetailPrice
		})
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

// azureCountries knows a country by the geography of a region, or by its place where the geography is a continent.
var azureCountries = map[string]string{
	"Australia": "AU", "Austria": "AT", "Belgium": "BE", "Brazil": "BR", "Canada": "CA", "Chile": "CL", "Denmark": "DK", "France": "FR", "Germany": "DE", "India": "IN", "Indonesia": "ID", "Israel": "IL", "Italy": "IT", "Japan": "JP", "Korea": "KR", "Malaysia": "MY", "Mexico": "MX", "New Zealand": "NZ", "Norway": "NO", "Poland": "PL", "Qatar": "QA", "Saudi Arabia": "SA", "South Africa": "ZA", "Spain": "ES", "Sweden": "SE", "Switzerland": "CH", "Taiwan": "TW", "UAE": "AE", "United Arab Emirates": "AE", "United Kingdom": "GB", "United States": "US",
	"Ireland": "IE", "Netherlands": "NL", "Hong Kong": "HK", "Singapore": "SG",
}

func (a *azure) offers(ctx context.Context) (Offers, error) {
	o := Offers{Currency: "USD"}
	type region struct {
		Name, DisplayName string
		Metadata          struct{ RegionType, RegionCategory, Geography, PhysicalLocation string }
	}
	err := azurePages(ctx, &a.arm, a.sub()+"/locations", url.Values{"api-version": {azureAccount}}, func(r region) {
		// The others are small neighbours for reserve copies. Every region costs two long questions.
		if r.Metadata.RegionType != "Physical" || r.Metadata.RegionCategory != "Recommended" {
			return
		}
		country := azureCountries[r.Metadata.Geography]
		if country == "" {
			country = azureCountries[r.Metadata.PhysicalLocation]
		}
		o.Places = append(o.Places, Place{ID: r.Name, Name: strings.TrimSuffix(r.DisplayName+", "+r.Metadata.PhysicalLocation, ", "), Country: country})
	})
	if err != nil || len(o.Places) == 0 {
		return o, err
	}
	if o.Systems, err = a.systems(ctx, o.Places[0].ID); err != nil {
		return o, err
	}

	var wg sync.WaitGroup
	var costs map[string]map[string]float64
	var wrong error
	wg.Go(func() { costs, wrong = a.costs(ctx) })
	sizes, failed, slots := make([][]Size, len(o.Places)), make([]error, len(o.Places)), make(chan struct{}, 6)
	for i, p := range o.Places {
		wg.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			sizes[i], failed[i] = a.sizes(ctx, p.ID)
		})
	}
	wg.Wait()
	if wrong != nil {
		return o, wrong
	}

	at := map[string]int{}
	for i, place := range o.Places {
		price := costs[place.ID]
		disk, address := price["E6 LRS Disk"], price["Standard IPv4 Static Public IP"]
		for _, s := range sizes[i] {
			hour := price[s.ID]
			if hour == 0 || disk == 0 || address == 0 {
				continue
			}
			n, known := at[s.ID]
			if !known {
				n = len(o.Sizes)
				at[s.ID], s.Prices = n, map[string]Price{}
				o.Sizes = append(o.Sizes, s)
			}
			month := (hour+address)*730 + disk
			o.Sizes[n].Prices[place.ID] = Price{Month: strconv.FormatFloat(month, 'f', 2, 64), Hour: strconv.FormatFloat(month/730, 'f', 4, 64)}
		}
	}
	if len(o.Sizes) > 0 {
		return o, nil
	}
	// One region that does not answer is left out; when none did, people read why.
	for _, err := range failed {
		if err != nil {
			return o, err
		}
	}
	return o, errLimit(azureName)
}

// sizes lists what this account may open in one region, without prices. A size that needs more cores than the account
// has left there is left out; new accounts have a limit of zero for many.
func (a *azure) sizes(ctx context.Context, place string) (out []Size, err error) {
	type usage struct {
		Limit, CurrentValue int
		Name                struct{ Value, LocalizedValue string }
	}
	left := map[string]int{}
	err = azurePages(ctx, &a.arm, a.sub()+"/providers/Microsoft.Compute/locations/"+url.PathEscape(place)+"/usages", url.Values{"api-version": {azureCompute}}, func(u usage) {
		if u.Name.LocalizedValue == "Total Regional vCPUs" {
			u.Name.Value = ""
		}
		left[strings.ToLower(u.Name.Value)] = u.Limit - u.CurrentValue
	})
	if err != nil {
		return nil, err
	}
	type sku struct {
		ResourceType, Name, Family string
		Capabilities               []struct{ Name, Value string }
		Restrictions               []struct{ Type string }
	}
	err = azurePages(ctx, &a.arm, a.sub()+"/providers/Microsoft.Compute/skus", url.Values{"api-version": {azureSkus}, "$filter": {"location eq '" + place + "'"}}, func(s sku) {
		if s.ResourceType != "virtualMachines" || !azureSizes.MatchString(s.Name) {
			return
		}
		// A restriction of the type Zone leaves the region itself open, and we order without a zone.
		if slices.ContainsFunc(s.Restrictions, func(r struct{ Type string }) bool { return r.Type == "Location" }) {
			return
		}
		n := Size{ID: s.Name, Name: strings.ReplaceAll(strings.TrimPrefix(s.Name, "Standard_"), "_", " "), Disk: azureDisk * gb, Arch: azureArch(s.Name), Own: strings.HasPrefix(s.Name, "Standard_D")}
		for _, c := range s.Capabilities {
			switch c.Name {
			case "vCPUs":
				n.Cores, _ = strconv.Atoi(c.Value)
			case "MemoryGB":
				memory, _ := strconv.ParseFloat(c.Value, 64)
				n.Memory = int64(memory * gb)
			}
		}
		for _, of := range []string{"", strings.ToLower(s.Family)} {
			if free, known := left[of]; known && free < n.Cores {
				return
			}
		}
		if n.Cores > 0 {
			out = append(out, n)
		}
	})
	return out, err
}

// azureImage says where a system stands in the list of images.
func azureImage(system, arch string) (publisher, offer, sku string) {
	name, version, _ := strings.Cut(system, "-")
	arm := arch == "arm64"
	switch {
	case name == "ubuntu" && arm:
		sku = "server-arm64"
	case name == "ubuntu":
		sku = "server"
	case arm:
		sku = version + "-arm64"
	default:
		sku = version + "-gen2"
	}
	if name == "ubuntu" {
		return "Canonical", "ubuntu-" + strings.Replace(version, ".", "_", 1) + "-lts", sku
	}
	return "Debian", system, sku
}

// systems lists what there is for both kinds of processors. The makers put their images into all regions at once, so one
// region is asked for all.
func (a *azure) systems(ctx context.Context, place string) (out []System, err error) {
	type named struct{ Name string }
	for _, publisher := range []string{"Canonical", "Debian"} {
		path := a.sub() + "/providers/Microsoft.Compute/locations/" + url.PathEscape(place) + "/publishers/" + publisher + "/artifacttypes/vmimage/offers"
		var offers []named
		if err := a.do(ctx, http.MethodGet, path, azureCompute, nil, &offers); err != nil {
			return nil, err
		}
		for _, o := range offers {
			name, version, _ := strings.Cut(strings.TrimSuffix(o.Name, "-lts"), "-")
			id := systemID(name, strings.Replace(version, "_", ".", 1))
			if id == "" {
				continue
			}
			_, offer, amd := azureImage(id, "amd64")
			_, _, arm := azureImage(id, "arm64")
			if offer != o.Name {
				continue
			}
			var skus []named
			if err := a.do(ctx, http.MethodGet, path+"/"+url.PathEscape(offer)+"/skus", azureCompute, nil, &skus); err != nil {
				return nil, err
			}
			if slices.Contains(skus, named{amd}) && slices.Contains(skus, named{arm}) {
				out = append(out, System{ID: id, Name: systemName(id)})
			}
		}
	}
	return out, nil
}

type azureMap = map[string]any

// template describes the server and all it needs. The key and the script come as secure parameters: Azure does not keep
// those, and reads nothing in them as a formula.
func (a *azure) template(w wish) azureMap {
	id := w.Mark
	publisher, offer, sku := azureImage(w.System, azureArch(w.Size))
	const firewall, network, address, card = "Microsoft.Network/networkSecurityGroups", "Microsoft.Network/virtualNetworks", "Microsoft.Network/publicIPAddresses", "Microsoft.Network/networkInterfaces"
	ref := func(kind string) azureMap { return azureMap{"id": a.part(id, kind)} }
	// When somebody deletes only the server on the pages of Azure, the rest goes with it.
	along := azureMap{"deleteOption": "Delete"}
	resource := func(kind, version string, properties azureMap, needs ...string) azureMap {
		after := []string{}
		for _, n := range needs {
			after = append(after, a.part(id, n))
		}
		return azureMap{"type": kind, "apiVersion": version, "name": id, "location": w.Place, "tags": azureMap{azureTag: id, "server": w.Name}, "dependsOn": after, "properties": properties}
	}
	ip := resource(address, azureNetwork, azureMap{"publicIPAllocationMethod": "Static", "publicIPAddressVersion": "IPv4"})
	ip["sku"] = azureMap{"name": "Standard"}
	return azureMap{
		"$schema": "https://schema.management.azure.com/schemas/2019-04-01/deploymentTemplate.json#", "contentVersion": "1.0.0.0",
		"parameters": azureMap{"key": azureMap{"type": "securestring"}, "script": azureMap{"type": "securestring"}},
		"resources": []azureMap{
			resource(firewall, azureNetwork, azureMap{"securityRules": []azureMap{{"name": "visitors", "properties": azureMap{
				"priority": 1000, "direction": "Inbound", "access": "Allow", "protocol": "Tcp", "sourceAddressPrefix": "*", "sourcePortRange": "*",
				"destinationAddressPrefix": "*", "destinationPortRanges": []string{"22", "80", "443"},
			}}}}),
			resource(network, azureNetwork, azureMap{
				"addressSpace": azureMap{"addressPrefixes": []string{"10.0.0.0/24"}},
				"subnets":      []azureMap{{"name": "server", "properties": azureMap{"addressPrefix": "10.0.0.0/24", "networkSecurityGroup": ref(firewall)}}},
			}, firewall),
			ip,
			resource(card, azureNetwork, azureMap{"ipConfigurations": []azureMap{{"name": "server", "properties": azureMap{
				"subnet":          azureMap{"id": a.part(id, network) + "/subnets/server"},
				"publicIPAddress": azureMap{"id": a.part(id, address), "properties": along},
			}}}}, network, address),
			resource("Microsoft.Compute/virtualMachines", azureCompute, azureMap{
				"hardwareProfile": azureMap{"vmSize": w.Size},
				"storageProfile": azureMap{
					"imageReference": azureMap{"publisher": publisher, "offer": offer, "sku": sku, "version": "latest"},
					"osDisk":         azureMap{"name": id, "createOption": "FromImage", "diskSizeGB": azureDisk, "deleteOption": "Delete", "managedDisk": azureMap{"storageAccountType": "StandardSSD_LRS"}},
				},
				// Azure allows no root here. The script, which cloud-init runs as root, lets the panel in.
				"osProfile": azureMap{"computerName": w.Name, "adminUsername": "gocker", "customData": "[parameters('script')]", "linuxConfiguration": azureMap{
					"disablePasswordAuthentication": true,
					"ssh":                           azureMap{"publicKeys": []azureMap{{"path": "/home/gocker/.ssh/authorized_keys", "keyData": "[parameters('key')]"}}},
				}},
				"networkProfile": azureMap{"networkInterfaces": []azureMap{{"id": a.part(id, card), "properties": azureMap{"primary": true, "deleteOption": "Delete"}}}},
			}, card),
		},
	}
}

// azureNo tells whether the company said no for good, and did not just fail to answer. An active deployment is one that
// was accepted before.
func azureNo(err error) bool {
	r := refused(err)
	return r.Status >= 400 && r.Status < 500 && r.Status != http.StatusUnauthorized && r.Status != http.StatusRequestTimeout && r.Status != http.StatusTooManyRequests && r.Code != "DeploymentActive"
}

// azureGone tells whether something is not there. A subscription that the key does not reach any more is answered with
// 404 too, and says nothing about the server in it.
func azureGone(err error) bool {
	r := refused(err)
	return r.Status == http.StatusNotFound && (r.Code == "ResourceGroupNotFound" || r.Code == "DeploymentNotFound" || r.Code == "ResourceNotFound")
}

func (a *azure) create(ctx context.Context, w wish) (machine, error) {
	if had, err := a.find(ctx, w.Mark); err != nil || len(had) > 0 {
		return append(had, machine{})[0], err
	}
	tags := azureMap{azureTag: w.Mark, "server": w.Name}
	if err := a.do(ctx, http.MethodPut, a.group(w.Mark), azureResources, azureMap{"location": w.Place, "tags": tags}, nil); err != nil {
		return machine{}, err
	}
	m := machine{ID: w.Mark}
	err := a.do(ctx, http.MethodPut, a.deployment(w.Mark), azureResources, azureMap{"properties": azureMap{"mode": "Incremental", "template": a.template(w), "parameters": azureMap{
		"key": azureMap{"value": w.Key}, "script": azureMap{"value": base64.StdEncoding.EncodeToString([]byte(w.Script))},
	}}}, nil)
	if err != nil && !azureNo(err) {
		return machine{}, err
	}
	if err == nil {
		// Some sizes are refused only a few seconds later. People read that now, and the address made for it goes again.
		wait, cancel := context.WithTimeout(ctx, 2*time.Minute)
		defer cancel()
		err = until(wait, func() (bool, error) {
			now, err := a.look(wait, w.Mark)
			if err == nil {
				m = now
			}
			return m.Address != "", err
		})
		// Any other error is only about the question: the order stands.
		if refused(err).Status != azureFailed {
			return m, nil
		}
	}
	clean, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Minute)
	defer cancel()
	if a.remove(clean, w.Mark) != nil {
		return m, err // something may be left that costs money, so the order must not forget it
	}
	return machine{}, err
}

// find needs no search: the mark is the name. A group with nothing in it costs nothing and is none. People can delete
// the record of the deployment, and what it made stays.
func (a *azure) find(ctx context.Context, mark string) ([]machine, error) {
	err := a.do(ctx, http.MethodGet, a.deployment(mark), azureResources, nil, nil)
	if azureGone(err) {
		var ours bool
		if ours, _, err = a.holds(ctx, mark); !ours && (err == nil || azureGone(err)) {
			return nil, nil
		}
	}
	if err != nil {
		return nil, err
	}
	return []machine{{ID: mark}}, nil
}

// azureMade are the kinds of what the template makes. All of it is called like the group.
var azureMade = []string{"microsoft.network/networksecuritygroups", "microsoft.network/virtualnetworks", "microsoft.network/publicipaddresses",
	"microsoft.network/networkinterfaces", "microsoft.compute/virtualmachines", "microsoft.compute/disks"}

// holds looks into the group of a server. Ours is what the template made, the extensions of the server and the hour at
// which it is switched off every day, both of which are nothing without it; other is something else. A name that only
// begins like ours proves nothing: Azure itself proposes such names for the disks and snapshots people add.
func (a *azure) holds(ctx context.Context, id string) (ours bool, other string, err error) {
	err = azurePages(ctx, &a.arm, a.group(id)+"/resources", url.Values{"api-version": {azureResources}}, func(x struct{ Name, Type string }) {
		name, kind := strings.ToLower(x.Name), strings.ToLower(x.Type)
		if name == id && slices.Contains(azureMade, kind) || strings.HasPrefix(name, id+"/") || name == "shutdown-computevm-"+id {
			ours = true
		} else {
			other = x.Name
		}
	})
	return ours, other, err
}

func (a *azure) look(ctx context.Context, id string) (machine, error) {
	m := machine{ID: id}
	var vm struct {
		Properties struct {
			ProvisioningState string
			InstanceView      struct {
				Statuses []struct{ Code, Message string }
			}
		}
	}
	err := a.arm.do(ctx, http.MethodGet, a.part(id, "Microsoft.Compute/virtualMachines"), url.Values{"api-version": {azureCompute}, "$expand": {"instanceView"}}, nil, &vm)
	if refused(err).Status == http.StatusNotFound { // the deployment knows why
		return m, a.ordered(ctx, id)
	}
	if err != nil {
		return m, err
	}
	var ip struct{ Properties struct{ IPAddress string } }
	if err := a.do(ctx, http.MethodGet, a.part(id, "Microsoft.Network/publicIPAddresses"), azureNetwork, nil, &ip); err != nil && refused(err).Status != http.StatusNotFound {
		return m, err
	}
	m.Address = ip.Properties.IPAddress
	var why azureError
	for _, s := range vm.Properties.InstanceView.Statuses {
		if s.Code == "PowerState/running" {
			m.Running = true
		}
		if code, failed := strings.CutPrefix(s.Code, "ProvisioningState/failed/"); failed {
			why = azureError{Code: code, Message: s.Message}
		}
	}
	if vm.Properties.ProvisioningState == "Failed" && !m.Running {
		return m, a.failed(why)
	}
	return m, nil
}

// ordered says how it stands with a server that is not there: nil when it is still to come.
func (a *azure) ordered(ctx context.Context, id string) error {
	var d struct {
		Properties struct {
			ProvisioningState string
			Error             azureError
		}
	}
	err := a.do(ctx, http.MethodGet, a.deployment(id), azureResources, nil, &d)
	switch state := d.Properties.ProvisioningState; {
	case azureGone(err) || err == nil && state == "Succeeded":
		return errGone
	case err == nil && (state == "Failed" || state == "Canceled"):
		return a.failed(d.Properties.Error)
	}
	return err
}

const azureFailed = http.StatusConflict // no question about a server is answered with it

// failed turns what went wrong after an order was accepted into the refusal it would have been before.
func (a *azure) failed(e azureError) error {
	raw, err := json.Marshal(azureMap{"error": e})
	if err != nil {
		return err
	}
	return a.arm.no(azureFailed, raw)
}

// remove deletes the group again when an attempt ended without success: then the group is there and not on its way out.
// What somebody else put into it would be lost with it, so then nothing is deleted.
func (a *azure) remove(ctx context.Context, id string) error {
	err := until(ctx, func() (bool, error) {
		var g struct {
			Properties struct{ ProvisioningState string }
		}
		err := a.do(ctx, http.MethodGet, a.group(id), azureResources, nil, &g)
		if err != nil || g.Properties.ProvisioningState == "Deleting" {
			return false, err
		}
		_, other, err := a.holds(ctx, id)
		if err != nil {
			return false, err
		}
		if other != "" {
			return false, core.Conflict("group_shared", core.Tf("The resource group %s at Azure also holds %s, which is not part of the server and would be deleted with it. Move or delete that there, then try again.", "Azure'daki %s kaynak grubunda sunucuya ait olmayan bir şey daha var: %s. Sunucuyla birlikte o da silinirdi. Onu orada taşıyın ya da silin, sonra yeniden deneyin.", id, other))
		}
		err = a.do(ctx, http.MethodDelete, a.group(id), azureResources, nil, nil)
		if refused(err).Code == "ResourceGroupBeingDeleted" {
			err = nil
		}
		return false, err
	})
	if azureGone(err) {
		return nil
	}
	return err
}

type azureError struct {
	Code    string       `json:"code"`
	Message string       `json:"message"`
	Details []azureError `json:"details,omitempty"`
}

// azureWords looks for the innermost error: the outer ones only say that there is one. Sometimes it stands as JSON in
// the message.
func azureWords(status int, body []byte) (code, said string) {
	var x struct{ Error azureError }
	if json.Unmarshal(body, &x) != nil {
		return "", ""
	}
	e := x.Error
	for len(e.Details) > 0 && e.Details[0].Code != "" {
		e = e.Details[0]
	}
	if code, said = azureWords(status, []byte(e.Message)); code != "" {
		return code, said
	}
	return e.Code, e.Message
}

func azureMeans(status int, code, said string) *core.Error {
	switch {
	case code == "SubscriptionNotFound", code == "InvalidSubscriptionId", code == "InvalidAuthenticationTokenTenant":
		return core.Bad("subscription", "no_subscription", core.T("This key does not reach the subscription. Check its ID, and that the app has a role there under Access control (IAM).", "Bu anahtar aboneliğe ulaşamıyor. Abonelik kimliğini ve uygulamanın orada Access control (IAM) altında bir rolü olduğunu kontrol edin."))
	case code == "SkuNotAvailable", strings.HasSuffix(code, "AllocationFailed"), code == "InvalidTemplateDeployment" && strings.Contains(said, "currently not available"):
		return errSoldOut(azureName)
	case strings.Contains(code, "QuotaExceeded"), code == "PublicIPCountLimitReached", code == "OperationNotAllowed" && strings.Contains(strings.ToLower(said), "quota"):
		return errLimit(azureName)
	case code == "MissingSubscriptionRegistration", code == "NoRegisteredProviderFound", code == "SubscriptionNotRegistered":
		return core.Unavailable("company_prepares", core.T("Azure is still getting your subscription ready for servers. Please try again in a few minutes.", "Azure aboneliğinizi sunucular için hâlâ hazırlıyor. Lütfen birkaç dakika sonra yeniden deneyin."))
	case code == "ReadOnlyDisabledSubscription":
		return errUnpaid(azureName)
	case code == "RequestDisallowedByPolicy": // comes as 403, and is a rule of the organisation, not of the key
		return errRefused(azureName, said)
	}
	return nil
}

func azureLoginWords(_ int, body []byte) (code, said string) {
	var x struct {
		Error string
		Said  string `json:"error_description"`
	}
	_ = json.Unmarshal(body, &x)
	said, _, _ = strings.Cut(x.Said, "\r\n")
	return x.Error, said
}

func azureLoginMeans(_ int, code, _ string) *core.Error {
	switch code {
	case "invalid_client", "unauthorized_client", "invalid_request": // the secret, the app or the tenant is wrong
		return errKey(azureName)
	}
	return nil
}
