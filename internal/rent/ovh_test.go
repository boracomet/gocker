package rent

import (
	"crypto/sha1"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

const (
	ovhApp, ovhSecret, ovhConsumer = "7kbG7Bk7S9Nt7ZSV", "EXEgWIz07P0HYwtQDs7cNIqCiQaWSuHF", "MtSwSrPpNjqfVSmJhLbPyr2i45lSwPU1"
	ovhProject                     = "0f1e2d3c4b5a69788796a5b4c3d2e1f0"
)

type ovhObj = map[string]any

// ovhCopy answers as https://api.eu.ovhcloud.com/1.0/cloud.json and the guides on docs.ovhcloud.com describe it. The
// price list holds lines of the real one, as it stood on 2026-12-25.
type ovhCopy struct {
	t          *testing.T
	mu         sync.Mutex
	next       int
	lists      map[string][]ovhObj // by path: "instance", "volume", "region/GRA11/floatingip", ...
	going      map[string]int      // the ID of what is being made or deleted → how often it is still seen
	refuse     map[string][2]string
	rules      []*regexp.Regexp // the rights of the key, "POST /cloud/project/.*/instance"
	catalogs   map[string]ovhObj
	subsidiary string
	project    ovhObj
	sent       ovhObj // the order of the server
	log        []string
}

func ovhFail(w http.ResponseWriter, status int, class, message string) {
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(ovhObj{"class": class, "message": message})
}

func ovhRow(code, subtype, storage string, cores, memory, disk int, price int64, os string, tags ...string) ovhObj {
	name, _, _ := strings.Cut(code, ".")
	return ovhObj{"planCode": code, "invoiceName": name, "product": "publiccloud-instance", "pricingType": "consumption",
		"addonFamilies": []ovhObj{{"name": "license", "addons": []string{"instance.windows-vcore-license.hour.consumption"}}, {"name": "local-storage", "exclusive": false, "mandatory": false, "addons": []string{"instance.local-storage-" + storage + "-gb.hour.consumption"}}},
		"pricings":      []ovhObj{{"capacities": []string{"consumption"}, "description": "hourly prices", "interval": 1, "intervalUnit": "hour", "price": price, "mode": "default", "strategy": "tiered"}},
		"blobs": ovhObj{"tags": tags, "commercial": ovhObj{"brick": "guaranteed-resources", "brickSubtype": subtype, "name": name},
			"technical": ovhObj{"name": name, "cpu": ovhObj{"cores": cores, "type": "vCore"}, "memory": ovhObj{"size": memory}, "os": ovhObj{"family": os}, "storage": ovhObj{"disks": []ovhObj{{"capacity": disk, "number": 1, "technology": "NVMe"}}, "raid": "local"}}}}
}

func ovhExtra(code string, price int64) ovhObj {
	return ovhObj{"planCode": code, "addonFamilies": []ovhObj{}, "blobs": nil, "pricings": []ovhObj{{"capacities": []string{"consumption"}, "interval": 0, "intervalUnit": "none", "price": price, "mode": "default"}}}
}

func ovhList(currency, subsidiary string, address, storage int64) ovhObj {
	return ovhObj{"catalogId": 10001, "locale": ovhObj{"currencyCode": currency, "subsidiary": subsidiary, "taxRate": 23}, "plans": []ovhObj{}, "products": []ovhObj{}, "addons": []ovhObj{
		ovhRow("b3-8.consumption", "general-purpose", "gen3", 2, 8, 50, 5120000, "linux", "active", "is_top"),
		ovhRow("b3-8.consumption.3AZ", "general-purpose", "gen3", 2, 8, 50, 5120000, "linux", "active"),
		ovhRow("b3-8.consumption.LZ.EU", "general-purpose", "gen3", 2, 8, 50, 5630000, "linux", "active"),
		ovhRow("d2-2.consumption", "discovery", "free", 1, 2, 25, 1040000, "linux", "active"),
		ovhRow("b2-7.consumption", "general-purpose", "free", 2, 7, 50, 7090000, "linux", "active"),
		ovhRow("win-b2-7.consumption", "general-purpose", "free", 2, 7, 50, 19070000, "windows", "active"),
		ovhRow("s1-8.consumption", "general-purpose", "free", 2, 8, 40, 4060000, "linux", "legacy"),
		ovhRow("l4-90.consumption", "", "free", 22, 90, 400, 75000000, "linux", "active"),
		ovhRow("b4-8.consumption", "general-purpose", "gen4", 2, 8, 50, 0, "linux", "active"),
		ovhExtra("instance.local-storage-gen3-gb.hour.consumption", storage), ovhExtra("instance.local-storage-gen4-gb.hour.consumption", 0), ovhExtra("instance.local-storage-free-gb.hour.consumption", 0),
		ovhExtra("publicip.ip.hour.consumption", address), ovhExtra("floatingip.floatingip.hour.consumption", 270000),
		{"planCode": "b3-8.monthly.postpaid", "addonFamilies": []ovhObj{}, "blobs": nil, "pricings": []ovhObj{{"intervalUnit": "month", "price": 1870000000}}},
	}}
}

func newOVHCopy(t *testing.T) *ovhCopy {
	c := &ovhCopy{t: t, lists: map[string][]ovhObj{}, going: map[string]int{}, refuse: map[string][2]string{}, subsidiary: "IE",
		project:  ovhObj{"project_id": ovhProject, "projectName": "apps", "planCode": "project.2018", "status": "ok", "unleash": true, "access": "full"},
		catalogs: map[string]ovhObj{"IE": ovhList("EUR", "IE", 270000, 14580), "CZ": ovhList("EUR", "IE", 0, 0), "US": ovhList("USD", "US", 0, 0)}}
	page, err := url.Parse(ovh.Make + "?" + ovh.Rights[0])
	if err != nil {
		t.Fatal(err)
	}
	for method, paths := range page.Query() { // the key may do what the page fills in, and nothing else
		for _, p := range paths {
			c.rules = append(c.rules, regexp.MustCompile("^"+method+" "+strings.ReplaceAll(regexp.QuoteMeta(p), `\*`, ".*")+"$"))
		}
	}
	for _, r := range [][3]string{{"GRA11", "fr", "region"}, {"UK1", "uk", "region"}, {"EU-WEST-PAR", "fr", "region-3-az"}, {"EU-SOUTH-LZ-MAD-A", "es", "localzone"}} {
		c.lists["region"] = append(c.lists["region"], ovhObj{"id": r[0], "name": r[0], "countryCode": r[1], "type": r[2], "status": "UP", "continentCode": "EU", "datacenterLocation": r[0][:2], "services": []ovhObj{{"name": "instance", "status": "UP"}}})
		for _, net := range [][2]string{{"metal-", "Ext-Net-Baremetal"}, {"ext-", "Ext-Net"}} {
			c.lists["network/public"] = append(c.lists["network/public"], ovhObj{"id": net[0] + r[0], "name": net[1], "type": "public", "status": "ACTIVE", "vlanId": 0, "regions": []ovhObj{{"region": r[0], "status": "ACTIVE", "openstackId": net[0] + r[0]}}})
		}
		suffix := map[string]string{"region-3-az": ".3AZ", "localzone": ".LZ.EU"}[r[2]]
		c.flavor("b3-8", r[0], "b3-8.consumption"+suffix, "linux")
		for i, name := range []string{"Ubuntu 24.04", "Ubuntu 25.10", "Debian 13", "Docker on Ubuntu 24.04", "Ubuntu 26.04", "Ubuntu 26.04"} {
			c.lists["image"] = append(c.lists["image"], ovhObj{"id": fmt.Sprintf("img-%s-%d", r[0], i), "name": name, "region": r[0], "status": "active", "visibility": "public", "type": "linux", "flavorType": nil, "user": "ubuntu", "minDisk": 0, "minRam": 0, "size": 2.21, "creationDate": fmt.Sprintf("2026-0%d-01T00:00:00Z", 9-i), "tags": []string{}})
		}
	}
	for _, name := range []string{"d2-2", "b2-7", "s1-8", "l4-90", "b4-8"} {
		c.flavor(name, "GRA11", name+".consumption", "linux")
	}
	c.flavor("b3-8-flex", "GRA11", "b3-8.consumption", "linux")
	c.flavor("win-b2-7", "GRA11", "win-b2-7.consumption", "windows")
	return c
}

func (c *ovhCopy) flavor(name, region, plan, os string) {
	c.lists["flavor"] = append(c.lists["flavor"], ovhObj{"id": "flv-" + name + "-" + region, "name": name, "region": region, "osType": os, "type": "ovh.ssd.eg", "available": true, "quota": 20, "disk": 50, "ram": 8000, "vcpus": 2, "planCodes": ovhObj{"hourly": plan, "monthly": nil, "license": nil}, "capabilities": []ovhObj{}})
}

func (c *ovhCopy) set(name, field string, v any) {
	for _, f := range c.lists["flavor"] {
		if f["name"] == name || name == "" {
			f[field] = v
		}
	}
}

func (c *ovhCopy) id(kind string) string { c.next++; return fmt.Sprintf("%s-%08d", kind, c.next) }

func (c *ovhCopy) add(list string, o ovhObj) string {
	id := c.id(list[strings.LastIndex(list, "/")+1:])
	o["id"] = id
	c.lists[list] = append(c.lists[list], o)
	return id
}

func (c *ovhCopy) orders(r *http.Request) bool {
	return r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/instance") && r.ContentLength > 2
}

func (c *ovhCopy) costs() (out []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for list, all := range c.lists {
		switch list {
		case "region", "network/public", "flavor", "image", "sshkey":
			continue
		}
		for _, o := range all {
			out = append(out, list+" "+o["id"].(string))
		}
	}
	slices.Sort(out)
	return out
}

func (c *ovhCopy) got(t *testing.T, w wish) {
	c.mu.Lock()
	defer c.mu.Unlock()
	key := ""
	for _, k := range c.lists["sshkey"] {
		if k["id"] == c.sent["sshKeyId"] {
			key, _ = k["publicKey"].(string)
		}
	}
	if c.sent["userData"] != w.Script || key != w.Key || c.sent["region"] != w.Place || !strings.HasPrefix(c.sent["name"].(string), w.Name) || c.sent["monthlyBilling"] != false {
		t.Errorf("ordered %v with the key %q, want %+v", c.sent, key, w)
	}
	for list, id := range map[string]any{"flavor": c.sent["flavorId"], "image": c.sent["imageId"]} {
		for _, o := range c.lists[list] {
			if o["id"] == id && (o["region"] != w.Place || o["name"] != map[string]string{"flavor": w.Size, "image": systemName(w.System)}[list]) {
				t.Errorf("another %s: %v", list, o)
			}
		}
	}
}

// signed is the check of the guide "First steps with the OVHcloud APIs". The clock of the copy is an hour ahead.
func (c *ovhCopy) signed(w http.ResponseWriter, r *http.Request, body []byte) bool {
	h := r.Header
	at, _ := strconv.ParseInt(h.Get("X-Ovh-Timestamp"), 10, 64)
	sum := sha1.Sum([]byte(ovhSecret + "+" + ovhConsumer + "+" + r.Method + "+http://" + r.Host + r.RequestURI + "+" + string(body) + "+" + h.Get("X-Ovh-Timestamp")))
	granted := slices.ContainsFunc(c.rules, func(x *regexp.Regexp) bool {
		return x.MatchString(r.Method + " " + strings.TrimPrefix(r.URL.Path, "/1.0"))
	})
	switch {
	case h.Get("X-Ovh-Application") == "":
		ovhFail(w, 401, "Client::Unauthorized", "You must login first")
	case h.Get("X-Ovh-Application") != ovhApp:
		ovhFail(w, 403, "Client::Forbidden", "This application key is invalid")
	case h.Get("X-Ovh-Consumer") != ovhConsumer:
		ovhFail(w, 403, "Client::Forbidden", "This credential does not exist")
	case time.Since(time.Unix(at, 0).Add(-time.Hour)).Abs() > time.Minute:
		ovhFail(w, 400, "Client::BadRequest", "Query out of time")
	case h.Get("X-Ovh-Signature") != fmt.Sprintf("$1$%x", sum):
		ovhFail(w, 400, "Client::BadRequest", "Invalid signature")
	case !granted:
		w.WriteHeader(403)
		_, _ = io.WriteString(w, `{"errorCode":"NOT_GRANTED_CALL","httpCode":"403 Forbidden","message":"This call has not been granted"}`)
	default:
		return true
	}
	return false
}

func (c *ovhCopy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	defer c.mu.Unlock()
	say := func(v any) { _ = json.NewEncoder(w).Encode(v) }
	body, _ := io.ReadAll(r.Body)
	c.log = append(c.log, r.Method+" "+strings.TrimPrefix(r.URL.Path, "/cloud/project/"+ovhProject))
	switch r.URL.Path {
	case "/auth/time":
		say(time.Now().Add(time.Hour).Unix())
		return
	case "/order/catalog/public/cloud":
		if list := c.catalogs[r.URL.Query().Get("ovhSubsidiary")]; list != nil {
			say(list)
			return
		}
		ovhFail(w, 400, "Client::BadRequest", "invalid ovhSubsidiary")
		return
	}
	if !c.signed(w, r, body) {
		return
	}
	if r.URL.Path == "/me" {
		say(ovhObj{"ovhSubsidiary": c.subsidiary, "currency": ovhObj{"code": "EUR", "symbol": "€"}, "country": c.subsidiary})
		return
	}
	path, ok := strings.CutPrefix(r.URL.Path, "/cloud/project/"+ovhProject)
	if !ok {
		ovhFail(w, 404, "Client::NotFound", "This service does not exist")
		return
	}
	path = strings.TrimPrefix(path, "/")
	list, id := path, ""
	if n := strings.LastIndex(path, "/"); n > 0 && !slices.Contains([]string{"network/public", "volume/snapshot"}, path) && !regexp.MustCompile(`^region/[^/]+/(floatingip|volumeBackup|workflow/backup)$`).MatchString(path) {
		list, id = path[:n], path[n+1:]
	}
	if no, ok := c.refuse[r.Method+" "+list]; ok && (r.Method == "GET" || len(body) > 2 || id != "" && !strings.HasPrefix(id, "00000000-")) {
		status, _ := strconv.Atoi(no[0])
		ovhFail(w, status, "Client::Error", no[1])
		return
	}
	at := func(id string) ovhObj {
		for _, o := range c.lists[list] {
			if o["id"] == id {
				return o
			}
		}
		return nil
	}
	switch o := at(id); {
	case path == "":
		say(c.project)
	case id != "" && o == nil:
		ovhFail(w, 404, "Client::NotFound", "The resource you requested does not exist")
	case r.Method == "GET" && id != "":
		c.step(list, o)
		say(o)
	case r.Method == "GET":
		out := []ovhObj{}
		for _, o := range slices.Clone(c.lists[list]) {
			if c.step(list, o); at(o["id"].(string)) == nil {
				continue
			}
			q := r.URL.Query()
			if q.Get("region") != "" && o["region"] != q.Get("region") && list != "sshkey" {
				continue
			}
			out = append(out, o)
		}
		say(out)
	case r.Method == "DELETE" && o["status"] == "DELETING":
		ovhFail(w, 409, "Client::Conflict", "It is being deleted already")
	case r.Method == "DELETE":
		o["status"], c.going[id] = "DELETING", 2
	case r.Method == "POST" && list == "sshkey":
		in := c.input(w, body, []string{"name", "publicKey"}, "region")
		if in != nil {
			o := ovhObj{"name": in["name"], "publicKey": in["publicKey"], "regions": []any{in["region"]}, "fingerPrint": "aa:bb"}
			c.add("sshkey", o)
			say(o)
		}
	case r.Method == "POST" && list == "instance":
		in := c.input(w, body, []string{"flavorId", "name", "region"}, "imageId", "sshKeyId", "networks", "userData", "monthlyBilling", "availabilityZone", "volumeId", "groupId", "autobackup")
		if in == nil {
			return
		}
		c.sent = in
		s := ovhObj{"name": in["name"], "region": in["region"], "status": "BUILD", "ipAddresses": []ovhObj{}, "created": "2026-12-25T00:00:00Z", "flavorId": in["flavorId"], "imageId": in["imageId"], "monthlyBilling": nil, "operationIds": []string{}}
		c.going[c.add("instance", s)] = 3
		say(s)
	default:
		ovhFail(w, 404, "Client::NotFound", "Got an invalid (or empty) URL")
	}
}

func (c *ovhCopy) input(w http.ResponseWriter, body []byte, must []string, may ...string) ovhObj {
	var in ovhObj
	_ = json.Unmarshal(body, &in)
	for _, f := range must {
		if in[f] == nil || in[f] == "" {
			ovhFail(w, 400, "Client::BadRequest", "["+f+"] Property is mandatory")
			return nil
		}
	}
	for f := range in {
		if !slices.Contains(append(must, may...), f) {
			ovhFail(w, 400, "Client::BadRequest", "["+f+"] Received undefined property")
			return nil
		}
	}
	return in
}

// step lets time go by for what is being made or deleted.
func (c *ovhCopy) step(list string, o ovhObj) {
	id := o["id"].(string)
	if c.going[id] == 0 {
		return
	}
	if c.going[id]--; c.going[id] > 0 {
		return
	}
	if o["status"] != "DELETING" {
		o["status"] = "ACTIVE"
		if nets, _ := json.Marshal(c.sent["networks"]); string(nets) == fmt.Sprintf(`[{"networkId":"ext-%s"}]`, o["region"]) {
			o["ipAddresses"] = []ovhObj{{"ip": "2001:41d0:304:300::1", "version": 6, "type": "public", "networkId": "x"}, {"ip": "10.0.0.5", "version": 4, "type": "private", "networkId": "y"}, {"ip": "203.0.113.101", "version": 4, "type": "public", "networkId": "x"}}
		}
		return
	}
	c.lists[list] = slices.DeleteFunc(c.lists[list], func(x ovhObj) bool { return x["id"] == id })
	if list == "instance" { // the company only detaches what else was on the server
		for _, v := range c.lists["volume"] {
			v["attachedTo"] = slices.DeleteFunc(slices.Clone(v["attachedTo"].([]string)), func(x string) bool { return x == id })
		}
		for at, all := range c.lists {
			for _, ip := range all {
				if strings.HasSuffix(at, "/floatingip") && ip["associatedEntity"] != nil && ip["associatedEntity"].(ovhObj)["id"] == "port-"+id {
					ip["associatedEntity"] = nil
				}
			}
		}
	}
}

var ovhGood = key{"app": ovhApp, "secret": ovhSecret, "consumer": ovhConsumer, "project": ovhProject, "where": "eu"}

func ovhTrial(change func(*ovhCopy)) trial {
	return trial{kind: ovh, good: ovhGood,
		wrong: key{"app": "WRONG7Bk7S9Nt7ZS", "secret": "WRONGIz07P0HYwtQDs7cNIqCiQaWSuHF", "consumer": "WRONGrPpNjqfVSmJhLbPyr2i45lSwPU1", "project": ovhProject, "where": "eu"},
		serve: func(t *testing.T) replica {
			c := newOVHCopy(t)
			if change != nil {
				change(c)
			}
			return c
		}}
}

func ovhOpen(t *testing.T, change func(*ovhCopy)) (company, *ovhCopy) {
	x := ovhTrial(change)
	c, r := x.open(t, x.good, nil)
	return c, r.(*ovhCopy)
}

func ovhCode(err error) string {
	var told *core.Error
	if errors.As(err, &told) {
		return told.Code
	}
	return fmt.Sprint(err)
}

func TestOVH(t *testing.T) { ovhTrial(nil).run(t) }

func TestOVHOffers(t *testing.T) {
	c, _ := ovhOpen(t, nil)
	o, err := c.offers(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	o.tidy()
	// b3-8 costs 0.0512 with 50 GB at 0.0001458 and an address at 0.0027. The disk of the older families is included.
	want := map[string]map[string]Price{
		"d2-2": {"GRA11": {Month: "9.563", Hour: "0.0131"}},
		"b3-8": {"GRA11": {Month: "44.6687", Hour: "0.06119"}, "UK1": {Month: "44.6687", Hour: "0.06119"}, "EU-WEST-PAR": {Month: "44.6687", Hour: "0.06119"}},
		"b2-7": {"GRA11": {Month: "53.728", Hour: "0.0736"}},
	}
	got := map[string]map[string]Price{}
	for _, s := range o.Sizes {
		got[s.ID] = s.Prices
	}
	if fmt.Sprint(got) != fmt.Sprint(want) || o.Currency != "EUR" {
		t.Errorf("%s\n got %v\nwant %v", o.Currency, got, want)
	}
	if s := o.Sizes[0]; s.ID != "d2-2" || s.Own || s.Cores != 1 || s.Memory != 2*gb || s.Disk != 25*gb || !o.Sizes[1].Own {
		t.Errorf("%+v", o.Sizes)
	}
	if fmt.Sprint(o.Places) != "[{GRA11 Gravelines (GRA11) FR} {EU-WEST-PAR Paris (EU-WEST-PAR) FR} {UK1 London (UK1) GB}]" {
		t.Errorf("%v", o.Places)
	}
	if fmt.Sprint(o.Systems) != "[{ubuntu-26.04 Ubuntu 26.04} {ubuntu-24.04 Ubuntu 24.04} {debian-13 Debian 13}]" {
		t.Errorf("%v", o.Systems)
	}
}

func TestOVHPriceLists(t *testing.T) {
	hours := func(subsidiary string) string {
		c, _ := ovhOpen(t, func(c *ovhCopy) { c.subsidiary = subsidiary })
		o, err := c.offers(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		out := o.Currency
		for _, s := range o.Sizes {
			out += " " + s.ID + "=" + s.Prices["GRA11"].Hour
		}
		return out
	}
	// The list for the Czech Republic is an old copy of the Irish one, without the prices of addresses and disks.
	if got := hours("CZ"); got != "EUR b2-7=0.0736 b3-8=0.06119 d2-2=0.0131" {
		t.Error(got)
	}
	// The one for the United States says 0 for both. The address costs as much as a Floating IP; nobody knows the disk.
	if got := hours("US"); got != "USD b2-7=0.0736 d2-2=0.0131" {
		t.Error(got)
	}
}

func TestOVHSoldOutAndLimit(t *testing.T) {
	for what, x := range map[string]struct {
		change func(*ovhCopy)
		want   string
	}{
		"not in stock": {func(c *ovhCopy) { c.set("", "available", false) }, "sold_out"},
		"limit":        {func(c *ovhCopy) { c.set("", "quota", 0) }, "account_limit"},
		"late limit":   {func(c *ovhCopy) { c.refuse["POST instance"] = [2]string{"403", "Quota exceeded for cores"} }, "account_limit"},
		"late full":    {func(c *ovhCopy) { c.refuse["POST instance"] = [2]string{"400", "No valid host was found."} }, "sold_out"},
		"other words":  {func(c *ovhCopy) { c.refuse["POST instance"] = [2]string{"403", "Region is closed"} }, "company_refused"},
		"no system":    {func(c *ovhCopy) { c.lists["image"] = nil }, "system_gone"},
		"no network":   {func(c *ovhCopy) { c.lists["network/public"] = nil }, "no_public_network"},
	} {
		c, r := ovhOpen(t, x.change)
		w := ordered
		w.Place, w.Size, w.System = "GRA11", "b3-8", "ubuntu-26.04"
		if _, err := c.create(t.Context(), w); ovhCode(err) != x.want {
			t.Errorf("%s: %v", what, err)
		}
		if left := r.costs(); len(left) > 0 {
			t.Errorf("%s: %v", what, left)
		}
	}
	c, r := ovhOpen(t, func(c *ovhCopy) { c.set("d2-2", "available", false); c.set("b2-7", "quota", 0) })
	o, err := c.offers(t.Context())
	if err != nil || len(o.Sizes) != 1 || o.Sizes[0].ID != "b3-8" {
		t.Errorf("%+v %v", o.Sizes, err)
	}
	r.set("", "quota", 0)
	if _, err := c.offers(t.Context()); ovhCode(err) != "account_limit" {
		t.Errorf("a full account: %v", err)
	}
}

func TestOVHCheck(t *testing.T) {
	for what, x := range map[string]struct {
		key    key
		change func(*ovhCopy)
		want   string
	}{
		"good":          {nil, nil, "<nil>"},
		"consumer":      {key{"consumer": "x"}, nil, "bad_key"},
		"secret":        {key{"secret": "x"}, nil, "bad_key"},
		"project":       {key{"project": "ffff"}, nil, "project_unknown"},
		"only reads":    {nil, func(c *ovhCopy) { c.rules = c.without("POST") }, "key_rights"},
		"no deleting":   {nil, func(c *ovhCopy) { c.rules = c.without("DELETE") }, "key_rights"},
		"no way to pay": {nil, func(c *ovhCopy) { c.project["planCode"] = "project.discovery" }, "account_payment"},
		"suspended":     {nil, func(c *ovhCopy) { c.project["status"] = "suspended" }, "project_closed"},
	} {
		k := key{}
		for id, v := range ovhGood {
			k[id] = v
		}
		for id, v := range x.key {
			k[id] = v
		}
		c, r := ovhTrial(x.change).open(t, k, nil)
		if err := c.check(t.Context()); ovhCode(err) != x.want {
			t.Errorf("%s: %v", what, err)
		}
		if len(r.costs()) > 0 {
			t.Errorf("%s bought %v", what, r.costs())
		}
	}
	if _, err := ovh.open(key{"where": "mars"}, ovh.Base, client()); ovhCode(err) != "bad_place_of_account" {
		t.Error(err)
	}
	for where, base := range map[string]string{"eu": "https://api.eu.ovhcloud.com/1.0", "CA ": "https://api.ca.ovhcloud.com/1.0", "us": "https://api.us.ovhcloud.com/1.0"} {
		if c, err := ovh.open(key{"where": where}, ovh.Base, client()); err != nil || c.(ovhAPI).base != base || c.(ovhAPI).open.base != base {
			t.Errorf("%s: %+v %v", where, c, err)
		}
	}
}

func (c *ovhCopy) without(method string) []*regexp.Regexp {
	return slices.DeleteFunc(slices.Clone(c.rules), func(x *regexp.Regexp) bool { return strings.HasPrefix(x.String(), "^"+method+" ") })
}

// belongings puts everything on a server that people can add to it at OVHcloud, and returns what of it costs money.
func (c *ovhCopy) belongings(id string) []string {
	v := c.add("volume", ovhObj{"region": "GRA11", "status": "in-use", "attachedTo": []string{id}, "description": "data"})
	c.add("volume/snapshot", ovhObj{"region": "GRA11", "status": "available", "volumeId": v})
	c.add("region/GRA11/volumeBackup", ovhObj{"region": "GRA11", "status": "ok", "volumeId": v})
	c.add("region/GRA11/floatingip", ovhObj{"region": "GRA11", "status": "active", "associatedEntity": ovhObj{"id": "port-" + id, "type": "instance", "ip": "10.0.0.5"}})
	c.add("snapshot", ovhObj{"region": "GRA11", "status": "active", "of": id})
	return slices.DeleteFunc(c.costs(), func(x string) bool { return x == "instance "+id })
}

func TestOVHRemove(t *testing.T) {
	for name, x := range map[string]struct {
		spoil func(r *ovhCopy, id string)
		fails string // how the first try ends
	}{
		"at once":     {func(*ovhCopy, string) {}, "<nil>"},
		"second try":  {func(r *ovhCopy, _ string) { r.refuse["DELETE instance"] = [2]string{"500", "Internal server error"} }, "company_away"},
		"on its way":  {func(r *ovhCopy, id string) { r.lists["instance"][0]["status"], r.going[id] = "DELETING", 6 }, "<nil>"},
		"broken":      {func(r *ovhCopy, _ string) { r.lists["instance"][0]["status"] = "ERROR" }, "<nil>"},
		"gone before": {func(r *ovhCopy, _ string) { r.lists["instance"] = nil }, "<nil>"},
	} {
		t.Run(name, func(t *testing.T) {
			c, r := ovhOpen(t, nil)
			w := ordered
			w.Place, w.Size, w.System = "GRA11", "b3-8", "ubuntu-26.04"
			m, err := c.create(t.Context(), w)
			if err != nil {
				t.Fatal(err)
			}
			theirs := r.belongings(m.ID)
			x.spoil(r, m.ID)
			if err := c.remove(t.Context(), m.ID); ovhCode(err) != x.fails {
				t.Fatalf("%v, asked %v", err, r.log)
			}
			clear(r.refuse)
			if err := c.remove(t.Context(), m.ID); err != nil {
				t.Fatal(err)
			}
			if left := r.costs(); len(theirs) != 5 || !slices.Equal(left, theirs) {
				t.Errorf("left %v, want %v", left, theirs)
			}
			for _, asked := range r.log {
				if strings.HasPrefix(asked, "DELETE ") && asked != "DELETE /instance/"+m.ID || strings.HasPrefix(asked, "PUT ") {
					t.Errorf("asked %s", asked)
				}
			}
		})
	}
	c, _ := ovhOpen(t, nil)
	if err := c.remove(t.Context(), ""); err == nil {
		t.Error("it deletes without a server")
	}
}

func TestOVHBrokenStart(t *testing.T) {
	c, r := ovhOpen(t, nil)
	w := ordered
	w.Place, w.Size, w.System = "GRA11", "b3-8", "debian-13"
	for range 2 { // the second server finds the key of the first
		w.Mark += "x"
		if _, err := c.create(t.Context(), w); err != nil {
			t.Fatal(err)
		}
	}
	if len(r.lists["sshkey"]) != 1 {
		t.Errorf("%v", r.lists["sshkey"])
	}
	r.lists["instance"][0]["status"], r.going = "ERROR", map[string]int{}
	id := r.lists["instance"][0]["id"].(string)
	if _, err := c.look(t.Context(), id); ovhCode(err) != "server_failed" {
		t.Error(err)
	}
	if all, err := c.find(t.Context(), ordered.Mark+"x"); err != nil || len(all) != 1 || all[0].ID != id {
		t.Errorf("%v %v", all, err)
	}
	if err := c.remove(t.Context(), id); err != nil {
		t.Error(err)
	}
}
