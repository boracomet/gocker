package rent

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/boracomet/gocker/internal/core"
)

const (
	azTenant = "aaaabbbb-0000-cccc-1111-dddd2222eeee"
	azClient = "00001111-aaaa-2222-bbbb-3333cccc4444"
	azSub    = "11112222-3333-4444-5555-666677778888"
	azSecret = "A1b~C2dE3fH4iJ5kL6m.N7oP8qR9sT0u+/&="
)

var azureGood = key{"tenant": azTenant, "client": azClient, "secret": azSecret, "subscription": azSub}

func azureTrial(serve func() *azureCopy) trial {
	wrong := key{"tenant": azTenant, "client": azClient, "secret": "wrong~secret~value", "subscription": azSub}
	return trial{kind: azureKind, good: azureGood, wrong: wrong, serve: func(*testing.T) replica { return serve() }}
}

// The account of the trial was connected before, so check has registered its subscription. azOpen begins without that.
func TestAzure(t *testing.T) {
	azureTrial(func() *azureCopy {
		c := newAzureCopy()
		c.registered["Microsoft.Compute"], c.registered["Microsoft.Network"] = true, true
		return c
	}).run(t)
}

// azureCopy answers as learn.microsoft.com and the published API descriptions (azure-rest-api-specs) show it.
type azureCopy struct {
	mu         sync.Mutex
	registered map[string]bool
	groups     map[string]*azureGroup
	state      string            // of the subscription
	role       string            // "none", "stranger", "reader" or "" for one that may do it
	refuse     string            // the body of the answer to a deployment, with status 400
	later      string            // the error of a deployment that fails after it made the address
	vmFails    string            // what stands after ProvisioningState/failed/
	limits     map[string]int    // by the name of the quota
	used       map[string]int    // of it
	restrict   map[string]string // the type of the restriction of a size
	busy       int               // so many questions for prices are refused first
	stubborn   int               // so many deletions end without success
	locked     bool              // nothing can be deleted
	tokens     int
	asked      []string
}

type azureGroup struct {
	location, state string
	tags            map[string]any
	deployment      string // its provisioningState, "" when there is none
	failure         json.RawMessage
	parts           map[string]azureMap // by type, as the template says them
	coming          []azureMap
	others          []string // what other people put into it
	seen            int      // questions since the virtual machine appeared
}

func newAzureCopy() *azureCopy {
	return &azureCopy{registered: map[string]bool{}, groups: map[string]*azureGroup{}, state: "Enabled", limits: map[string]int{}, used: map[string]int{}, restrict: map[string]string{}}
}

func (c *azureCopy) orders(r *http.Request) bool {
	return r.Method == http.MethodPut && strings.Contains(r.URL.Path, "/providers/Microsoft.Resources/deployments/")
}

func (c *azureCopy) costs() (out []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for name, g := range c.groups {
		for kind := range g.parts {
			switch kind {
			case "Microsoft.Compute/virtualMachines":
				out = append(out, "server "+name, "disk "+name)
			case "Microsoft.Network/publicIPAddresses":
				out = append(out, "address "+name)
			}
		}
	}
	return out
}

func (c *azureCopy) got(t *testing.T, w wish) {
	c.mu.Lock()
	defer c.mu.Unlock()
	g := c.groups[w.Mark]
	if g == nil || g.location != w.Place || g.tags["gocker"] != w.Mark {
		t.Fatalf("group %+v", g)
	}
	vm := g.parts["Microsoft.Compute/virtualMachines"]
	if vm == nil {
		t.Fatal("no server")
	}
	if dig(vm, "tags", "gocker") != w.Mark || dig(vm, "location") != w.Place || dig(vm, "properties", "hardwareProfile", "vmSize") != w.Size || dig(vm, "properties", "osProfile", "computerName") != w.Name {
		t.Errorf("server %v", vm)
	}
	script, err := base64.StdEncoding.DecodeString(dig(vm, "properties", "osProfile", "customData").(string))
	if err != nil || string(script) != w.Script {
		t.Errorf("script %q %v", script, err)
	}
	line := dig(vm, "properties", "osProfile", "linuxConfiguration", "ssh", "publicKeys", 0)
	if dig(line, "keyData") != w.Key || dig(line, "path") != "/home/"+dig(vm, "properties", "osProfile", "adminUsername").(string)+"/.ssh/authorized_keys" {
		t.Errorf("key %v", line)
	}
	image := dig(vm, "properties", "storageProfile", "imageReference")
	if want := "Canonical ubuntu-26_04-lts server"; !strings.HasPrefix(fmt.Sprint(dig(image, "publisher"), " ", dig(image, "offer"), " ", dig(image, "sku")), want) {
		t.Errorf("image %v", image)
	}
	if dig(vm, "properties", "storageProfile", "osDisk", "managedDisk", "storageAccountType") != "StandardSSD_LRS" || dig(vm, "properties", "storageProfile", "osDisk", "diskSizeGB") != 64.0 {
		t.Error("the disk is not the one in the price")
	}
	rules := dig(g.parts["Microsoft.Network/networkSecurityGroups"], "properties", "securityRules").([]any)
	if len(rules) != 1 || fmt.Sprint(dig(rules[0], "properties", "destinationPortRanges")) != "[22 80 443]" || dig(rules[0], "properties", "access") != "Allow" || dig(rules[0], "properties", "sourceAddressPrefix") != "*" {
		t.Errorf("open: %v", rules)
	}
}

// dig follows names and numbers into JSON, nil when something is missing.
func dig(x any, path ...any) any {
	for _, p := range path {
		switch p := p.(type) {
		case string:
			m, _ := x.(map[string]any)
			x = m[p]
		case int:
			l, _ := x.([]any)
			if p >= len(l) {
				return nil
			}
			x = l[p]
		}
	}
	return x
}

func say(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	if body != nil {
		_ = json.NewEncoder(w).Encode(body)
	}
}

func azNo(w http.ResponseWriter, status int, code, message string) {
	say(w, status, azureMap{"error": azureMap{"code": code, "message": message}})
}

func (c *azureCopy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.asked = append(c.asked, r.Method+" "+r.URL.Path)
	switch {
	case strings.HasSuffix(r.URL.Path, "/oauth2/v2.0/token"):
		c.signIn(w, r)
		return
	case r.URL.Path == "/api/retail/prices":
		c.priceList(w, r)
		return
	case r.Header.Get("Authorization") != "Bearer eyJ0eXAi.token":
		azNo(w, 401, "InvalidAuthenticationToken", "The access token is invalid.")
		return
	case r.URL.Query().Get("api-version") == "":
		azNo(w, 400, "MissingApiVersionParameter", "The api-version query parameter (?api-version=) is required for all requests.")
		return
	}
	if c.role == "stranger" {
		azNo(w, 401, "InvalidAuthenticationTokenTenant", "The access token is from the wrong issuer. It must match the tenant associated with this subscription.")
		return
	}
	path := strings.Split(strings.TrimPrefix(r.URL.Path, "/"), "/")
	if path[0] != "subscriptions" || len(path) < 2 || path[1] != azSub || c.role == "none" {
		azNo(w, 404, "SubscriptionNotFound", "The subscription could not be found.")
		return
	}
	if c.role == "reader" && r.Method != http.MethodGet {
		azNo(w, 403, "AuthorizationFailed", "The client with object id does not have authorization to perform action over scope.")
		return
	}
	switch rest := path[2:]; {
	case len(rest) == 0 && r.Method == http.MethodGet:
		say(w, 200, azureMap{"id": "/subscriptions/" + azSub, "subscriptionId": azSub, "tenantId": azTenant, "displayName": "Example", "state": c.state})
	case len(rest) == 1 && rest[0] == "locations":
		say(w, 200, azureMap{"value": azLocations})
	case len(rest) == 3 && rest[0] == "providers" && rest[2] == "register" && r.Method == http.MethodPost:
		c.registered[rest[1]] = true
		say(w, 200, azureMap{"namespace": rest[1], "registrationState": "Registering"})
	case len(rest) > 2 && rest[0] == "providers" && rest[1] == "Microsoft.Compute":
		c.compute(w, r, rest[2:])
	case len(rest) >= 2 && strings.EqualFold(rest[0], "resourceGroups"):
		c.group(w, r, rest[1], rest[2:])
	default:
		azNo(w, 404, "InvalidResourceType", "The resource type could not be found.")
	}
}

func (c *azureCopy) signIn(w http.ResponseWriter, r *http.Request) {
	no := func(status int, code, said string, n int) {
		say(w, status, azureMap{"error": code, "error_description": said + "\r\nTrace ID: 0000aaaa-11bb-cccc-dd22-eeeeee333333\r\nTimestamp: 2016-01-09 02:02:12Z", "error_codes": []int{n}})
	}
	if r.Method != http.MethodPost || r.Header.Get("Content-Type") != "application/x-www-form-urlencoded" || r.ParseForm() != nil {
		no(400, "invalid_request", "AADSTS900144: The request body must contain the following parameter: 'grant_type'.", 900144)
		return
	}
	switch f := r.PostForm; {
	case r.URL.Path != "/"+azTenant+"/oauth2/v2.0/token":
		no(400, "invalid_request", "AADSTS90002: Tenant not found.", 90002)
	case f.Get("grant_type") != "client_credentials":
		no(400, "unsupported_grant_type", "AADSTS70003: The app requested an unsupported grant type.", 70003)
	case f.Get("client_id") != azClient:
		no(400, "unauthorized_client", "AADSTS700016: The application wasn't found in the directory/tenant.", 700016)
	case f.Get("client_secret") != azSecret:
		no(401, "invalid_client", "AADSTS7000215: Invalid client secret is provided.", 7000215)
	case f.Get("scope") != "https://management.azure.com/.default":
		no(400, "invalid_scope", "AADSTS70011: The provided value for the input parameter 'scope' is not valid.", 70011)
	default:
		c.tokens++
		say(w, 200, azureMap{"token_type": "Bearer", "expires_in": 3599, "access_token": "eyJ0eXAi.token"})
	}
}

func azLocation(name, display, geography, place, category string) azureMap {
	return azureMap{"name": name, "type": "Region", "displayName": display, "metadata": azureMap{"geography": geography, "physicalLocation": place, "regionCategory": category, "regionType": "Physical"}}
}

var azLocations = []azureMap{
	azLocation("westeurope", "West Europe", "Europe", "Netherlands", "Recommended"),
	azLocation("germanywestcentral", "Germany West Central", "Germany", "Frankfurt", "Recommended"),
	azLocation("germanynorth", "Germany North", "Germany", "Berlin", "Other"),
	{"name": "europe", "type": "Region", "displayName": "Europe", "metadata": azureMap{"regionCategory": "Other", "regionType": "Logical"}},
}

// Each entry: name, family, cores, memory in GB.
var azSkus = [][4]string{
	{"Standard_B2ts_v2", "standardBsv2Family", "2", "1"}, {"Standard_B2pts_v2", "standardBpsv2Family", "2", "1"}, {"Standard_B2as_v2", "standardBasv2Family", "2", "8"},
	{"Standard_D4s_v6", "standardDSv6Family", "4", "16"}, {"Standard_D2ds_v5", "standardDDSv5Family", "2", "8"}, {"Standard_DC2es_v5", "standardDCEV5Family", "2", "8"},
	{"Standard_B1s", "standardBSFamily", "1", "1"}, {"Standard_NC4as_T4_v3", "Standard NCASv3_T4 Family", "4", "28"}, {"Standard_B2ats_v2", "standardBasv2Family", "2", "0.5"},
}

func (c *azureCopy) compute(w http.ResponseWriter, r *http.Request, rest []string) {
	if r.Method != http.MethodGet {
		azNo(w, 405, "MethodNotAllowed", "")
		return
	}
	if !c.registered["Microsoft.Compute"] {
		azNo(w, 409, "MissingSubscriptionRegistration", "The subscription is not registered to use namespace 'Microsoft.Compute'")
		return
	}
	q := r.URL.Query()
	switch {
	case len(rest) == 1 && rest[0] == "skus":
		place, ok := strings.CutPrefix(q.Get("$filter"), "location eq '")
		if place, ok = strings.CutSuffix(place, "'"); !ok {
			azNo(w, 400, "BadRequest", "only a filter for one location, or the answer is far too long")
			return
		}
		// The list comes in pages of four.
		from, _ := strconv.Atoi(q.Get("$skiptoken"))
		list := []azureMap{}
		for _, s := range azSkus[from:min(from+4, len(azSkus))] {
			restrictions := []azureMap{}
			if kind := c.restrict[s[0]]; kind != "" {
				restrictions = append(restrictions, azureMap{"type": kind, "values": []string{place}, "reasonCode": "NotAvailableForSubscription"})
			}
			list = append(list, azureMap{"resourceType": "virtualMachines", "name": s[0], "tier": "Standard", "family": s[1], "locations": []string{place}, "restrictions": restrictions,
				"capabilities": []azureMap{{"name": "MaxResourceVolumeMB", "value": "0"}, {"name": "vCPUs", "value": s[2]}, {"name": "MemoryGB", "value": s[3]}}})
		}
		list = append(list, azureMap{"resourceType": "disks", "name": "Standard_D4s_v6", "locations": []string{place}})
		out := azureMap{"value": list}
		if from+4 < len(azSkus) {
			out["nextLink"] = "https://management.azure.com" + r.URL.Path + "?api-version=" + q.Get("api-version") + "&$filter=" + url.PathEscape(q.Get("$filter")) + "&$skiptoken=" + strconv.Itoa(from+4)
		}
		say(w, 200, out)
	case len(rest) == 3 && rest[0] == "locations" && rest[2] == "usages":
		list := []azureMap{{"unit": "Count", "currentValue": 0, "limit": 2500, "name": azureMap{"value": "availabilitySets", "localizedValue": "Availability Sets"}}}
		for name, n := range c.limits {
			value := name
			if name == "Total Regional vCPUs" {
				value = "cores"
			}
			list = append(list, azureMap{"unit": "Count", "currentValue": c.used[name], "limit": n, "name": azureMap{"value": value, "localizedValue": name}})
		}
		say(w, 200, azureMap{"value": list})
	case len(rest) >= 7 && rest[0] == "locations" && rest[2] == "publishers" && strings.Join(rest[4:7], "/") == "artifacttypes/vmimage/offers":
		var names []string
		switch strings.Join(append([]string{rest[3]}, rest[7:]...), " ") {
		case "Canonical":
			names = []string{"0001-com-ubuntu-server-jammy", "ubuntu-24_04-lts", "ubuntu-24_04-lts-daily", "ubuntu-26_04-lts", "ubuntu-26_10"}
		case "Canonical ubuntu-24_04-lts skus", "Canonical ubuntu-26_04-lts skus":
			names = []string{"minimal", "server", "server-arm64", "server-gen1"}
		case "Debian":
			names = []string{"debian-11", "debian-12", "debian-13", "debian-13-daily", "debian-14"}
		case "Debian debian-12 skus", "Debian debian-13 skus":
			n := rest[7][len("debian-"):]
			names = []string{n, n + "-arm64", n + "-gen2"}
		case "Debian debian-14 skus": // not there yet for Arm
			names = []string{"14", "14-gen2"}
		default:
			azNo(w, 404, "NotFound", "Artifact not found.")
			return
		}
		list := []azureMap{} // this one is a bare list
		for _, n := range names {
			list = append(list, azureMap{"name": n, "location": rest[1], "id": r.URL.Path + "/" + n})
		}
		say(w, 200, list)
	default:
		azNo(w, 404, "InvalidResourceType", "")
	}
}

func azPrice(region, sku, product, meter, unit string, price float64, from string) azureMap {
	return azureMap{"currencyCode": "USD", "tierMinimumUnits": 0.0, "retailPrice": price, "unitPrice": price, "armRegionName": region, "effectiveStartDate": from, "productName": product, "meterName": meter, "unitOfMeasure": unit, "type": "Consumption", "armSkuName": sku}
}

// priceList knows the rows a filter can ask for, and takes them out by the words in the filter.
func (c *azureCopy) priceList(w http.ResponseWriter, r *http.Request) {
	if c.busy > 0 {
		c.busy--
		http.Error(w, "Too many requests at this point. Please retry after some time.", 429)
		return
	}
	filter, old := r.URL.Query().Get("$filter"), "2023-09-01T00:00:00Z"
	if !strings.HasPrefix(filter, "priceType eq 'Consumption' and ") {
		say(w, 400, azureMap{"Error": azureMap{"Code": "BadRequest", "Message": "Invalid OData parameters supplied"}})
		return
	}
	var rows []azureMap
	for _, x := range []azureMap{
		azPrice("westeurope", "", "IP Addresses", "Standard IPv4 Static Public IP", "1 Hour", 0.005, old),
		azPrice("germanywestcentral", "", "IP Addresses", "Standard IPv4 Static Public IP", "1 Hour", 0.005, old),
		azPrice("westeurope", "", "Standard SSD Managed Disks", "E6 LRS Disk", "1/Month", 4.8, old),
		azPrice("westeurope", "", "Standard SSD Managed Disks", "E6 LRS Disk Mount", "1/Month", 0.611, old),
		azPrice("germanywestcentral", "", "Standard SSD Managed Disks", "E6 LRS Disk", "1/Month", 5.76, old),
		azPrice("westeurope", "Standard_B2ts_v2", "Virtual Machines Bsv2 Series", "B2ts v2 Spot", "1 Hour", 0.0108, old),
		azPrice("westeurope", "Standard_B2ts_v2", "Virtual Machines Bsv2 Series Windows", "B2ts v2", "1 Hour", 0.0212, old),
		azPrice("westeurope", "Standard_B2ts_v2", "Virtual Machines Bsv2 Series", "B2ts v2", "1 Hour", 0.012, old),
		azPrice("westeurope", "Standard_B2ts_v2", "Virtual Machines Bsv2 Series", "B2ts v2", "1 Hour", 0.99, "2999-01-01T00:00:00Z"),
		azPrice("germanywestcentral", "Standard_B2ts_v2", "Virtual Machines Bsv2 Series", "B2ts v2", "1 Hour", 0.0125, old),
		azPrice("westeurope", "Standard_B2pts_v2", "Virtual Machines Bpsv2 Series", "B2pts v2", "1 Hour", 0.0096, old),
		azPrice("westeurope", "Standard_B2as_v2", "Virtual Machines Basv2 Series", "B2as v2", "1 Hour", 0.0864, old),
		azPrice("westeurope", "Standard_B2ats_v2", "Virtual Machines Basv2 Series", "B2ats v2", "1 Hour", 0.0108, old),
		azPrice("westeurope", "Standard_D4s_v6", "Virtual Machines Dsv6 Series", "D4s v6", "1 Hour", 0.23, old),
	} {
		meter, product := x["meterName"].(string), x["productName"].(string)
		named := strings.Contains(filter, "productName eq '"+product+"'")
		exact := strings.Contains(filter, "meterName eq '"+meter+"'")
		ends := strings.Contains(filter, "endswith(meterName,'"+meter[len(meter)-2:]+"')")
		if exact && (named || product == "IP Addresses") || named && ends {
			rows = append(rows, x)
		}
	}
	// Pages of three; the real ones hold a thousand.
	from, _ := strconv.Atoi(r.URL.Query().Get("$skip"))
	from = min(from, len(rows))
	page := rows[from:min(from+3, len(rows))]
	out := azureMap{"BillingCurrency": "USD", "Items": page, "NextPageLink": nil, "Count": len(page)}
	if from+3 < len(rows) {
		out["NextPageLink"] = "https://prices.azure.com:443/api/retail/prices?api-version=2023-01-01-preview&$filter=" + url.PathEscape(filter) + "&$skip=" + strconv.Itoa(from+3)
	}
	say(w, 200, out)
}

func (c *azureCopy) group(w http.ResponseWriter, r *http.Request, name string, rest []string) {
	g := c.groups[name]
	if g != nil {
		c.move(name, g)
		g = c.groups[name]
	}
	var body map[string]any
	if r.Method == http.MethodPut {
		if json.NewDecoder(r.Body).Decode(&body) != nil {
			azNo(w, 400, "InvalidRequestContent", "The request content was invalid.")
			return
		}
	}
	if len(rest) == 0 && r.Method == http.MethodPut {
		place, _ := body["location"].(string)
		if place == "" {
			azNo(w, 400, "LocationRequired", "The location property is required for this definition.")
			return
		}
		tags, _ := body["tags"].(map[string]any)
		if g != nil && g.state == "Deleting" {
			azNo(w, 409, "ResourceGroupBeingDeleted", "The resource group is in deprovisioning state and cannot perform this operation.")
			return
		}
		if g != nil { // what is in it stays
			g.tags = tags
			say(w, 200, azureMap{"name": name, "location": g.location, "properties": azureMap{"provisioningState": g.state}})
			return
		}
		c.groups[name] = &azureGroup{location: place, tags: tags, state: "Succeeded", parts: map[string]azureMap{}}
		say(w, 201, azureMap{"name": name, "location": place, "properties": azureMap{"provisioningState": "Succeeded"}})
		return
	}
	if g == nil {
		azNo(w, 404, "ResourceGroupNotFound", "Resource group '"+name+"' could not be found.")
		return
	}
	kind := ""
	if len(rest) == 4 && rest[0] == "providers" {
		kind = rest[1] + "/" + rest[2]
	}
	switch {
	case len(rest) == 0 && r.Method == http.MethodGet:
		say(w, 200, azureMap{"name": name, "location": g.location, "tags": g.tags, "properties": azureMap{"provisioningState": g.state}})
	case len(rest) == 1 && rest[0] == "resources" && r.Method == http.MethodGet:
		all := []azureMap{}
		for _, n := range g.others {
			all = append(all, azureMap{"name": n, "type": "Microsoft.Compute/disks"})
		}
		for kind := range g.parts {
			all = append(all, azureMap{"name": name, "type": kind})
			if kind == "Microsoft.Compute/virtualMachines" {
				all = append(all, azureMap{"name": strings.ToUpper(name) + "/AzureMonitorLinuxAgent", "type": kind + "/extensions"},
					azureMap{"name": dig(map[string]any(g.parts[kind]), "properties", "storageProfile", "osDisk", "name"), "type": "Microsoft.Compute/disks"})
			}
		}
		// Pages of two.
		slices.SortFunc(all, func(a, b azureMap) int {
			return strings.Compare(fmt.Sprint(a["name"], a["type"]), fmt.Sprint(b["name"], b["type"]))
		})
		from, _ := strconv.Atoi(r.URL.Query().Get("$skiptoken"))
		list := all[min(from, len(all)):min(from+2, len(all))]
		out := azureMap{"value": list}
		if from+2 < len(all) {
			out["nextLink"] = "https://management.azure.com" + r.URL.Path + "?api-version=2025-04-01&$skiptoken=" + strconv.Itoa(from+2)
		}
		say(w, 200, out)
	case len(rest) == 0 && r.Method == http.MethodDelete && c.locked:
		azNo(w, 409, "ScopeLocked", "The scope cannot perform delete operation because following scope(s) are locked.")
	case len(rest) == 0 && r.Method == http.MethodDelete:
		g.state = "Deleting"
		say(w, 202, nil)
	case kind == "Microsoft.Resources/deployments" && r.Method == http.MethodPut:
		if g.state == "Deleting" {
			azNo(w, 409, "ResourceGroupBeingDeleted", "The resource group is in deprovisioning state and cannot perform this operation.")
			return
		}
		if g.deployment == "Accepted" || g.deployment == "Running" {
			azNo(w, 409, "DeploymentActive", "Unable to edit or replace deployment 'server': previous deployment is still active.")
			return
		}
		if c.refuse != "" {
			w.WriteHeader(400)
			_, _ = w.Write([]byte(c.refuse))
			return
		}
		parts, err := azTemplate(name, body)
		if err != nil {
			azNo(w, 400, "InvalidTemplate", err.Error())
			return
		}
		g.deployment, g.coming = "Accepted", parts
		say(w, 201, azureMap{"name": rest[3], "properties": azureMap{"provisioningState": "Accepted", "mode": "Incremental"}})
	case kind == "Microsoft.Resources/deployments" && r.Method == http.MethodGet && g.deployment != "":
		p := azureMap{"provisioningState": g.deployment}
		if g.failure != nil {
			p["error"] = g.failure
		}
		say(w, 200, azureMap{"name": rest[3], "properties": p})
	case r.Method == http.MethodGet && g.parts[kind] != nil && dig(map[string]any(g.parts[kind]), "name") == rest[3]:
		say(w, 200, c.shown(g, kind, r.URL.Query().Get("$expand")))
	case kind == "Microsoft.Resources/deployments" && r.Method == http.MethodGet:
		azNo(w, 404, "DeploymentNotFound", "Deployment 'server' could not be found.")
	default:
		azNo(w, 404, "ResourceNotFound", "The Resource '"+kind+"' under resource group '"+name+"' was not found.")
	}
}

// move lets time pass: every question finds the group one step further.
func (c *azureCopy) move(name string, g *azureGroup) {
	switch {
	case g.state == "Deleting" && c.stubborn > 0:
		c.stubborn--
		g.state = "Succeeded"
	case g.state == "Deleting":
		delete(c.groups, name)
	case len(g.coming) > 0:
		g.deployment = "Running"
		kind := g.coming[0]["type"].(string)
		if c.later != "" && kind == "Microsoft.Compute/virtualMachines" {
			g.deployment, g.failure, g.coming = "Failed", json.RawMessage(c.later), nil
			return
		}
		g.parts[kind], g.coming = g.coming[0], g.coming[1:]
	case g.deployment == "Running":
		g.seen++
		if g.seen > 4 {
			g.deployment = "Succeeded"
		}
	}
}

func (c *azureCopy) shown(g *azureGroup, kind, expand string) azureMap {
	x := azureMap{"name": g.parts[kind]["name"], "location": g.location}
	switch kind {
	case "Microsoft.Network/publicIPAddresses":
		x["properties"] = azureMap{"provisioningState": "Succeeded", "ipAddress": "20.50.60.70", "publicIPAddressVersion": "IPv4"}
	case "Microsoft.Compute/virtualMachines":
		state, view := "Creating", []azureMap{{"code": "ProvisioningState/creating", "level": "Info"}}
		if g.seen > 3 {
			state, view = "Succeeded", []azureMap{{"code": "ProvisioningState/succeeded", "level": "Info"}, {"code": "PowerState/running", "level": "Info", "displayStatus": "VM running"}}
			if c.vmFails != "" {
				state, view = "Failed", []azureMap{{"code": "ProvisioningState/failed/" + c.vmFails, "level": "Error", "message": "Allocation failed."}}
			}
		}
		p := azureMap{"provisioningState": state}
		if expand == "instanceView" {
			p["instanceView"] = azureMap{"statuses": view}
		}
		x["properties"] = p
	}
	return x
}

// azTemplate checks a template as Azure does before it accepts it, puts the parameters in, and returns the resources in
// the order in which they can be made.
func azTemplate(group string, body map[string]any) ([]azureMap, error) {
	if m := dig(body, "properties", "mode"); m != "Incremental" {
		return nil, fmt.Errorf("mode %v", m)
	}
	template, _ := dig(body, "properties", "template").(map[string]any)
	if template["$schema"] == nil || template["contentVersion"] == nil {
		return nil, errors.New("$schema and contentVersion are required")
	}
	values := map[string]any{}
	declared, _ := template["parameters"].(map[string]any)
	given, _ := dig(body, "properties", "parameters").(map[string]any)
	for name := range given {
		if kind, _ := dig(declared, name, "type").(string); !strings.EqualFold(kind, "securestring") {
			return nil, fmt.Errorf("parameter %s would be kept in the history", name)
		}
		values["[parameters('"+name+"')]"] = dig(given, name, "value")
	}
	var fill func(x any) (any, error)
	fill = func(x any) (any, error) {
		var err error
		switch x := x.(type) {
		case string:
			if v, ok := values[x]; ok {
				return v, nil
			}
			if strings.HasPrefix(x, "[") {
				err = fmt.Errorf("unknown expression %s", x)
			}
		case map[string]any:
			for k := range x {
				if x[k], err = fill(x[k]); err != nil {
					break
				}
			}
		case []any:
			for i := range x {
				if x[i], err = fill(x[i]); err != nil {
					break
				}
			}
		}
		return x, err
	}
	list, err := fill(template["resources"])
	if err != nil {
		return nil, err
	}
	var out []azureMap
	ids := map[string]bool{}
	resources, _ := list.([]any)
	for len(out) < len(resources) {
		before := len(out)
		for _, x := range resources {
			r, _ := x.(map[string]any)
			for _, need := range []string{"type", "apiVersion", "name", "location", "properties"} {
				if r[need] == nil {
					return nil, fmt.Errorf("%v lacks %s", r["type"], need)
				}
			}
			id := "/subscriptions/" + azSub + "/resourceGroups/" + group + "/providers/" + r["type"].(string) + "/" + r["name"].(string)
			after, _ := r["dependsOn"].([]any)
			if ids[id] || slices.ContainsFunc(after, func(d any) bool { return !ids[d.(string)] }) {
				continue
			}
			// Whatever it points at has to be made before it.
			for _, other := range resources {
				their := "/subscriptions/" + azSub + "/resourceGroups/" + group + "/providers/" + dig(other, "type").(string) + "/" + dig(other, "name").(string)
				raw, _ := json.Marshal(r["properties"])
				if their != id && strings.Contains(string(raw), `"`+their) && !slices.Contains(after, any(their)) {
					return nil, fmt.Errorf("%s uses %s and does not wait for it", id, their)
				}
			}
			if err := azResource(r); err != nil {
				return nil, err
			}
			ids[id] = true
			out = append(out, r)
		}
		if len(out) == before {
			return nil, errors.New("something is waited for that is not there")
		}
	}
	return out, nil
}

func azResource(r map[string]any) error {
	p := r["properties"]
	switch r["type"] {
	case "Microsoft.Network/networkSecurityGroups":
		for _, k := range []string{"priority", "protocol", "access", "direction", "sourceAddressPrefix", "sourcePortRange", "destinationAddressPrefix"} {
			if dig(p, "securityRules", 0, "properties", k) == nil {
				return fmt.Errorf("SecurityRuleParameterMissing %s", k)
			}
		}
	case "Microsoft.Network/virtualNetworks":
		if dig(p, "addressSpace", "addressPrefixes", 0) == nil || dig(p, "subnets", 0, "properties", "addressPrefix") == nil {
			return errors.New("the network has no addresses")
		}
	case "Microsoft.Network/publicIPAddresses":
		if dig(r, "sku", "name") != "Standard" || dig(p, "publicIPAllocationMethod") != "Static" {
			return errors.New("the SKU Basic is retired, and Standard has to be Static")
		}
	case "Microsoft.Network/networkInterfaces":
		if dig(p, "ipConfigurations", 0, "properties", "subnet", "id") == nil || dig(p, "ipConfigurations", 0, "properties", "publicIPAddress", "id") == nil {
			return errors.New("the card has no network or no address")
		}
	case "Microsoft.Compute/virtualMachines":
		os := dig(p, "osProfile")
		if user, _ := dig(os, "adminUsername").(string); user == "" || user == "root" || user == "admin" {
			return errors.New("the Admin Username specified is not allowed")
		}
		if dig(os, "linuxConfiguration", "disablePasswordAuthentication") != true || dig(os, "computerName") == nil {
			return errors.New("osProfile")
		}
		if data, err := base64.StdEncoding.DecodeString(fmt.Sprint(dig(os, "customData"))); err != nil || len(data) > 65535 {
			return errors.New("Custom data in OSProfile must be in Base64 encoding and with a maximum length of 87380 characters")
		}
		if dig(p, "storageProfile", "osDisk", "createOption") != "FromImage" || dig(p, "storageProfile", "imageReference", "version") != "latest" || dig(p, "networkProfile", "networkInterfaces", 0, "id") == nil {
			return errors.New("storageProfile or networkProfile")
		}
		arm := strings.Contains(fmt.Sprint(dig(p, "hardwareProfile", "vmSize")), "p")
		if image, _ := dig(p, "storageProfile", "imageReference", "sku").(string); arm != strings.HasSuffix(image, "-arm64") {
			return fmt.Errorf("the image %s is for another processor", image)
		}
	default:
		return fmt.Errorf("InvalidResourceType %v", r["type"])
	}
	return nil
}

// azOpen connects to a copy, after the check that everybody goes through first.
func azOpen(t *testing.T, c *azureCopy) company {
	t.Helper()
	s := httptest.NewServer(c)
	t.Cleanup(s.Close)
	a, err := azureKind.open(azureGood, s.URL, client())
	if err != nil {
		t.Fatal(err)
	}
	if err := a.check(t.Context()); err != nil {
		t.Fatal(err)
	}
	return a
}

func azCode(err error) string {
	var told *core.Error
	if errors.As(err, &told) {
		return told.Code
	}
	return ""
}

func azWish() wish {
	w := ordered
	w.Place, w.Size, w.System = "westeurope", "Standard_B2ts_v2", "ubuntu-26.04"
	return w
}

func TestAzureOffers(t *testing.T) {
	c := newAzureCopy()
	c.busy = 3
	c.limits["Total Regional vCPUs"] = 4
	c.restrict["Standard_D4s_v6"] = "Zone"
	o, err := azOpen(t, c).offers(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	o.tidy()
	var sizes []string
	for _, s := range o.Sizes {
		sizes = append(sizes, fmt.Sprintf("%s|%s|%d|%d|%d|%s|%v|%v", s.ID, s.Name, s.Cores, s.Memory/gb, s.Disk/gb, s.Arch, s.Own, s.Prices))
	}
	// (0.012 + 0.005) dollars an hour for 730 hours and 4.80 for the disk are 17.21.
	want := []string{
		"Standard_B2pts_v2|B2pts v2|2|1|64|arm64|false|map[westeurope:{15.46 0.0212}]",
		"Standard_B2ts_v2|B2ts v2|2|1|64|amd64|false|map[germanywestcentral:{18.54 0.0254} westeurope:{17.21 0.0236}]",
		"Standard_B2as_v2|B2as v2|2|8|64|amd64|false|map[westeurope:{71.52 0.0980}]",
		"Standard_D4s_v6|D4s v6|4|16|64|amd64|true|map[westeurope:{176.35 0.2416}]",
	}
	if !slices.Equal(sizes, want) {
		t.Errorf("got\n%s\nwant\n%s", strings.Join(sizes, "\n"), strings.Join(want, "\n"))
	}
	if got := fmt.Sprint(o.Places); got != "[{germanywestcentral Germany West Central, Frankfurt DE} {westeurope West Europe, Netherlands NL}]" {
		t.Error(got)
	}
	if got := fmt.Sprint(o.Systems); got != "[{ubuntu-26.04 Ubuntu 26.04} {ubuntu-24.04 Ubuntu 24.04} {debian-13 Debian 13} {debian-12 Debian 12}]" {
		t.Error(got)
	}
	if c.tokens != 1 {
		t.Errorf("signed in %d times", c.tokens)
	}
}

func TestAzureOffersOnlyWhatTheAccountMayOpen(t *testing.T) {
	c := newAzureCopy()
	c.restrict["Standard_B2ts_v2"] = "Location"
	c.limits["standardbasv2FAMILY"] = 0
	c.limits["Total Regional vCPUs"], c.used["Total Regional vCPUs"] = 13, 10
	a := azOpen(t, c)
	o, err := a.offers(t.Context())
	if err != nil || len(o.Sizes) != 1 || o.Sizes[0].ID != "Standard_B2pts_v2" {
		t.Errorf("%+v %v", o.Sizes, err)
	}
	c.used["Total Regional vCPUs"] = 12
	if _, err := a.offers(t.Context()); azCode(err) != "account_limit" {
		t.Error(err)
	}
}

func TestAzureCheck(t *testing.T) {
	for _, x := range []struct {
		what, want string
		set        func(c *azureCopy, k key)
	}{
		{"another tenant", "bad_key", func(_ *azureCopy, k key) { k["tenant"] = "nobody" }},
		{"another app", "bad_key", func(_ *azureCopy, k key) { k["client"] = "nobody" }},
		{"another subscription", "no_subscription", func(_ *azureCopy, k key) { k["subscription"] = "nobody" }},
		{"a subscription of another tenant", "no_subscription", func(c *azureCopy, _ key) { c.role = "stranger" }},
		{"no role", "no_subscription", func(c *azureCopy, _ key) { c.role = "none" }},
		{"may only read", "key_rights", func(c *azureCopy, _ key) { c.role = "reader" }},
		{"disabled", "account_payment", func(c *azureCopy, _ key) { c.state = "Disabled" }},
		{"warned", "account_payment", func(c *azureCopy, _ key) { c.state = "Warned" }},
		{"past due", "", func(c *azureCopy, _ key) { c.state = "PastDue" }},
		{"spaces around it", "", func(_ *azureCopy, k key) { k["secret"] = " " + k["secret"] + "\n" }},
	} {
		c, k := newAzureCopy(), key{}
		for id, v := range azureGood {
			k[id] = v
		}
		x.set(c, k)
		s := httptest.NewServer(c)
		a, _ := azureKind.open(k, s.URL, client())
		if err := a.check(t.Context()); azCode(err) != x.want || (err == nil) != (x.want == "") {
			t.Errorf("%s: %v", x.what, err)
		}
		s.Close()
	}
}

func TestAzureRefusals(t *testing.T) {
	outer := func(inner string) string {
		return `{"error":{"code":"InvalidTemplateDeployment","message":"The template deployment 'server' is not valid. See inner errors for details.","details":[` + inner + `]}}`
	}
	for _, x := range []struct{ body, want string }{
		{outer(`{"code":"SkuNotAvailable","message":"The requested VM size is currently not available in location 'westeurope'."}`), "sold_out"},
		{`{"error":{"code":"InvalidTemplateDeployment","message":"The template deployment failed with error: The requested size for resource 'x' is currently not available in location 'westeurope' zones '' for subscription 'y'."}}`, "sold_out"},
		{outer(`{"code":"OperationNotAllowed","message":"Operation results in exceeding quota limits of Core. Maximum allowed: 4, Current in use: 4, Additional requested: 2."}`), "account_limit"},
		{outer(`{"code":"QuotaExceeded","message":"Operation could not be completed as it results in exceeding approved standardDSv5Family Cores quota."}`), "account_limit"},
		{outer(`{"code":"PublicIPCountLimitReached","message":"Cannot create more public IP addresses."}`), "account_limit"},
		{outer(`{"code":"OperationNotAllowed","message":"This is not possible with this size."}`), "company_refused"},
		{`{"error":{"code":"ReadOnlyDisabledSubscription","message":"The subscription is disabled."}}`, "account_payment"},
		{`{"error":{"code":"RequestDisallowedByPolicy","message":"A policy does not allow this."}}`, "company_refused"},
	} {
		c := newAzureCopy()
		a := azOpen(t, c)
		c.refuse = x.body
		if m, err := a.create(t.Context(), azWish()); azCode(err) != x.want {
			t.Errorf("%s: %+v %v", x.body, m, err)
		}
		if len(c.groups) > 0 {
			t.Errorf("%s left the group", x.want)
		}
	}
}

// A deployment that was accepted can still fail, when the address was made already.
func TestAzureFailsInTheMiddle(t *testing.T) {
	c := newAzureCopy()
	a := azOpen(t, c)
	c.later = `{"code":"DeploymentFailed","message":"At least one resource deployment operation failed.","details":[{"code":"Conflict","message":"{\"error\":{\"code\":\"SkuNotAvailable\",\"message\":\"not available\"}}"}]}`
	c.stubborn = 2
	if m, err := a.create(t.Context(), azWish()); azCode(err) != "sold_out" {
		t.Fatalf("%+v %v", m, err)
	}
	if left := c.costs(); len(left) > 0 || len(c.groups) > 0 {
		t.Errorf("still there: %v", left)
	}
}

// The panel ends while the deployment runs: what was made is found by the mark, and goes.
func TestAzureCreateBrokeOff(t *testing.T) {
	c := newAzureCopy()
	a := azOpen(t, c)
	ctx, stop := context.WithCancel(t.Context())
	c.later = `{"code":"AllocationFailed","message":"no room"}`
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c.ServeHTTP(w, r)
		if c.orders(r) {
			stop()
		}
	}))
	defer s.Close()
	broken, _ := azureKind.open(azureGood, s.URL, client())
	_, _ = broken.create(ctx, azWish())
	all, err := a.find(t.Context(), ordered.Mark)
	if err != nil || len(all) != 1 {
		t.Fatalf("%+v %v", all, err)
	}
	for n := 0; err == nil && n < 20; n++ {
		_, err = a.look(t.Context(), all[0].ID)
	}
	if azCode(err) != "sold_out" {
		t.Errorf("look: %v", err)
	}
	if len(c.costs()) == 0 {
		t.Fatal("nothing was left, so this shows nothing")
	}
	if err := a.remove(t.Context(), all[0].ID); err != nil || len(c.costs()) > 0 {
		t.Errorf("%v %v", err, c.costs())
	}
}

func TestAzureOnceForOneMark(t *testing.T) {
	c := newAzureCopy()
	a := azOpen(t, c)
	first, err := a.create(t.Context(), azWish())
	if err != nil {
		t.Fatal(err)
	}
	again, err := a.create(t.Context(), azWish())
	n := len(slices.DeleteFunc(slices.Clone(c.asked), func(s string) bool { return !strings.HasPrefix(s, "PUT ") || !strings.Contains(s, "/deployments/") }))
	if err != nil || again.ID != first.ID || n != 1 {
		t.Errorf("%+v %v, ordered %d times", again, err, n)
	}
}

// No room for the server after it was accepted: people read that, and the group can go.
func TestAzureNoRoom(t *testing.T) {
	c := newAzureCopy()
	a := azOpen(t, c)
	c.vmFails = "AllocationFailed"
	m, err := a.create(t.Context(), azWish())
	for n := 0; err == nil && n < 20; n++ {
		_, err = a.look(t.Context(), m.ID)
	}
	if azCode(err) != "sold_out" {
		t.Errorf("%v", err)
	}
	if err := a.remove(t.Context(), ordered.Mark); err != nil || len(c.costs()) > 0 {
		t.Errorf("%v %v", err, c.costs())
	}
}

// What stands in the key and the script is no formula of a template, whatever it looks like.
func TestAzureCarriesEveryCharacter(t *testing.T) {
	c := newAzureCopy()
	a := azOpen(t, c)
	w := azWish()
	w.Key = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIJx1v8b0 [parameters('x')] \"ü\" \\"
	w.Script = "#!/bin/sh\n[ -n \"$x\" ] && echo '[parameters(''key'')]' \\ \x00\xff ğü\r\n"
	w.Size = "Standard_B2pts_v2"
	if _, err := a.create(t.Context(), w); err != nil {
		t.Fatal(err)
	}
	c.got(t, w)
}

// A key that does not reach the subscription any more must not read as "the server is gone": it goes on costing money.
func TestAzureOutOfReachIsNotGone(t *testing.T) {
	c := newAzureCopy()
	a := azOpen(t, c)
	m, err := a.create(t.Context(), azWish())
	if err != nil {
		t.Fatal(err)
	}
	for _, role := range []string{"none", "stranger"} {
		c.role = role
		_, look := a.look(t.Context(), m.ID)
		found, find := a.find(t.Context(), ordered.Mark)
		for what, err := range map[string]error{"look": look, "find": find, "remove": a.remove(t.Context(), m.ID)} {
			if azCode(err) != "no_subscription" {
				t.Errorf("%s, %s: %v %v", role, what, found, err)
			}
		}
	}
	if len(c.costs()) == 0 {
		t.Error("nothing is left, so this shows nothing")
	}
}

// What other people put into the group is not deleted with the server.
func TestAzureLeavesWhatOthersMade(t *testing.T) {
	c := newAzureCopy()
	a := azOpen(t, c)
	m, err := a.create(t.Context(), azWish())
	if err != nil {
		t.Fatal(err)
	}
	// The portal proposes the second name for a new disk.
	for _, name := range []string{"a-shop-database", ordered.Mark + "_DataDisk_0", ordered.Mark + "-snapshot"} {
		c.groups[ordered.Mark].others = []string{name}
		if err := a.remove(t.Context(), m.ID); azCode(err) != "group_shared" || !strings.Contains(err.Error(), name) || c.groups[ordered.Mark] == nil || c.groups[ordered.Mark].state == "Deleting" {
			t.Errorf("%s: %v", name, err)
		}
	}
	c.groups[ordered.Mark].others = nil
	if err := a.remove(t.Context(), m.ID); err != nil || len(c.groups) > 0 {
		t.Errorf("%v %v", err, c.costs())
	}
}

// The order was refused after the address was made, and the address cannot be deleted: create names what is left.
func TestAzureRefusedAndNotCleaned(t *testing.T) {
	c := newAzureCopy()
	a := azOpen(t, c)
	c.later, c.locked = `{"code":"AllocationFailed","message":"no room"}`, true
	m, err := a.create(t.Context(), azWish())
	if azCode(err) != "sold_out" || m.ID != ordered.Mark || len(c.costs()) == 0 {
		t.Fatalf("%+v %v %v", m, err, c.costs())
	}
	if err := a.remove(t.Context(), m.ID); azCode(err) != "company_refused" {
		t.Error(err)
	}
}

// While we wait for the address, an answer that is only about the question does not end a server that is being made.
func TestAzureKeepsTheOrderWhenAQuestionIsRefused(t *testing.T) {
	c := newAzureCopy()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/virtualMachines/"+ordered.Mark) {
			azNo(w, 403, "AuthorizationFailed", "The client does not have authorization.")
			return
		}
		c.ServeHTTP(w, r)
	}))
	defer s.Close()
	a := azOpen(t, c)
	front, _ := azureKind.open(azureGood, s.URL, client())
	if m, err := front.create(t.Context(), azWish()); err != nil || m.ID != ordered.Mark {
		t.Errorf("%+v %v", m, err)
	}
	if all, err := a.find(t.Context(), ordered.Mark); err != nil || len(all) != 1 {
		t.Errorf("%+v %v", all, err)
	}
}

// Two at once: the second is refused, and must not delete what the first one is making.
func TestAzureSecondOrderAtTheSameMoment(t *testing.T) {
	c := newAzureCopy()
	a := azOpen(t, c)
	first := true
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if first && c.orders(r) {
			first = false
			c.ServeHTTP(httptest.NewRecorder(), r.Clone(r.Context()))
			azNo(w, 409, "DeploymentActive", "previous deployment is still active")
			return
		}
		c.ServeHTTP(w, r)
	}))
	defer s.Close()
	front, _ := azureKind.open(azureGood, s.URL, client())
	if m, err := front.create(t.Context(), azWish()); err == nil {
		t.Errorf("%+v", m)
	}
	if all, err := a.find(t.Context(), ordered.Mark); err != nil || len(all) != 1 {
		t.Errorf("%+v %v", all, err)
	}
}

// People can delete the record of a deployment on the pages of Azure. The server stays.
func TestAzureFindsWithoutTheDeployment(t *testing.T) {
	c := newAzureCopy()
	a := azOpen(t, c)
	if _, err := a.create(t.Context(), azWish()); err != nil {
		t.Fatal(err)
	}
	c.groups[ordered.Mark].deployment = ""
	if all, err := a.find(t.Context(), ordered.Mark); err != nil || len(all) != 1 {
		t.Errorf("%+v %v", all, err)
	}
}

func TestAzureScriptTooLong(t *testing.T) {
	c := newAzureCopy()
	a := azOpen(t, c)
	w := azWish()
	w.Script = "#!/bin/sh\n" + strings.Repeat("#", 65535)
	if m, err := a.create(t.Context(), w); azCode(err) != "company_refused" || m.ID != "" || len(c.groups) > 0 {
		t.Errorf("%+v %v", m, err)
	}
}
