package rent

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

// ionosCopy answers as https://api.ionos.com/docs/cloud/v6 and https://api.ionos.com/docs/billing/v3 describe it.
type ionosCopy struct {
	t       *testing.T
	mu      sync.Mutex
	n       int
	centers []*ionosCopyCenter
	gone    map[string]int // data centers that are being deleted: how often they still show up
	log     []*ionosCopyRequest
	ordered map[string]any // the server as it was sent

	products  string
	ipLimit   int // of dynamic addresses, 0 = none is shown
	ipsUsed   int
	most      int    // data centers in one page, whatever is asked for
	fail      string // the server is accepted, and its making then fails with these words
	refuse    string // the server is refused at once with these words
	noBilling bool   // the user is no administrator any more: they see no prices, and nothing that others made
	contract  string // of the token
	queued    int    // how often the order for the server is still seen waiting, with no server yet
	stuck     string // deleting a data center is accepted, and then fails with these words
	busyNo    bool   // a data center that is being deleted refuses to be deleted
}

type ionosCopyRequest struct{ id, made, method, url, status, words string }

type ionosCopyCenter struct {
	id, made string
	busy     int
	waiting  *ionosCopyServer
	props    map[string]any
	lans     []map[string]any
	volumes  []map[string]any // on no server
	balancer bool
	servers  []*ionosCopyServer
}

type ionosCopyServer struct {
	id, made string
	props    map[string]any
	volumes  []map[string]any
	nics     []map[string]any
}

const (
	ionosToken  = "eyJ0eXAiOiJKV1QiLCJraWQiO-good"
	ionosBasic  = "15f67991-0f51-4efc-a8ad-ef1fb31a480c"
	ionosMemory = "25f67991-0f51-4efc-a8ad-ef1fb31a480c"
	ionosUbuntu = "d6ad1576-fde9-4696-aa41-1ebd75bdaf49"
)

func ionosProductJSON(id, desc, unit, cost string) string {
	return fmt.Sprintf(`{"meterId":%q,"meterDesc":%q,"unit":%q,"type":"consumption","deprecated":false,"unitCost":{"quantity":%q,"unit":"EUR"}}`, id, desc, unit, cost)
}

func newIonosCopy(t *testing.T) *ionosCopy {
	return &ionosCopy{t: t, gone: map[string]int{}, contract: "31805900", products: strings.Join([]string{
		ionosProductJSON("C01000", "1h core AMD", "1hour", "0.02"),
		ionosProductJSON("CUBES1100", "1h of IONOS Cloud Cubes XS (1 vCPU, 1 GB RAM, 30 GB storage)", "1hour", "0.0028"),
		ionosProductJSON("CUBES2100", "1h of IONOS Cloud Basic Cube XS (1 vCPU, 2 GB RAM, 60 GB storage)", "1hour", "0.007"),
		ionosProductJSON("CUBES2200", "1h of IONOS Cloud Basic Cube S (2 vCPU, 4 GB RAM, 120 GB storage)", "1hour", "0.013"),
		ionosProductJSON("CUBES2210", "1h of IONOS Cloud Memory Cube S (2 vCPU, 8 GB RAM, 120 GB storage)", "1hour", "0.017"),
	}, ",")}
}

func (c *ionosCopy) id() string {
	c.n++
	return fmt.Sprintf("%08d-0f51-4efc-a8ad-ef1fb31a480c", c.n)
}

// asked writes a request down, as IONOS does with everything that changes something.
func (c *ionosCopy) asked(w http.ResponseWriter, method, path, status, words string) *ionosCopyRequest {
	q := &ionosCopyRequest{id: c.id(), made: fmt.Sprintf("2026-12-25T10:%02d:00.000Z", len(c.log)), method: method, url: "https://api.ionos.com" + path, status: status, words: words}
	c.log = append([]*ionosCopyRequest{q}, c.log...)
	w.Header().Set("Location", "https://api.ionos.com/cloudapi/v6/requests/"+q.id+"/status")
	return q
}

func (c *ionosCopy) orders(r *http.Request) bool {
	return r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/servers")
}

func (c *ionosCopy) costs() (out []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, d := range c.centers {
		for _, s := range d.servers {
			out = append(out, "server "+s.id)
			for _, v := range s.volumes {
				out = append(out, fmt.Sprint("disk ", v["id"]))
			}
		}
		for _, v := range d.volumes {
			out = append(out, fmt.Sprint("disk ", v["id"]))
		}
	}
	return out
}

func (c *ionosCopy) got(t *testing.T, w wish) {
	c.mu.Lock()
	defer c.mu.Unlock()
	d := c.centers[0]
	if d.props["description"] != w.Mark || d.props["location"] != w.Place {
		t.Errorf("data center %v", d.props)
	}
	s := d.servers[0]
	v := s.volumes[0]["properties"].(map[string]any)
	script, err := base64.StdEncoding.DecodeString(v["userData"].(string))
	if err != nil || string(script) != w.Script {
		t.Errorf("script %q %v", script, err)
	}
	if keys := v["sshKeys"].([]any); len(keys) != 1 || keys[0] != w.Key {
		t.Errorf("keys %v", keys)
	}
	if s.props["templateUuid"] != w.Size || s.props["hostname"] != w.Name || v["image"] != ionosUbuntu {
		t.Errorf("server %v %v", s.props, v)
	}
	n := s.nics[0]["properties"].(map[string]any)
	if n["firewallActive"] == true { // an active firewall without rules lets nobody in
		t.Error("the ports are closed")
	}
	if d.lans[0]["properties"].(map[string]any)["public"] != true || fmt.Sprint(n["lan"]) != d.lans[0]["id"] {
		t.Error("the server is not on the internet")
	}
}

func (c *ionosCopy) no(w http.ResponseWriter, status int, code, said string) {
	w.WriteHeader(status)
	fmt.Fprintf(w, `{"httpStatus":%d,"messages":[{"errorCode":%q,"message":%q}]}`, status, code, said)
}

func ionosSay(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

var ionosCopyPath = regexp.MustCompile(`^/cloudapi/v6/datacenters/([^/]+)(/servers)?$`)

func (c *ionosCopy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if r.Header.Get("Authorization") != "Bearer "+ionosToken {
		c.no(w, 401, "315", "Unauthorized")
		return
	}
	depth, _ := strconv.Atoi(r.URL.Query().Get("depth"))
	list := func(items string) {
		if depth < 1 {
			items = ""
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"x","type":"collection","items":[`+items+`]}`)
	}
	var body map[string]any
	if r.Method == "POST" {
		if r.Header.Get("Content-Type") != "application/json" {
			c.no(w, 415, "306", "Unsupported media type")
			return
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			c.no(w, 400, "100", "Parse error")
			return
		}
	}
	path := r.Method + " " + r.URL.Path
	at := ionosCopyPath.FindStringSubmatch(r.URL.Path)
	switch {
	case strings.HasPrefix(path, "GET /billing/") && strings.HasSuffix(path, "/products"):
		if c.noBilling || path != "GET /billing/"+c.contract+"/products" {
			ionosSay(w, 403, struct{}{})
			return
		}
		_, _ = io.WriteString(w, `{"metadata":{"contractId":"31805900","customerId":"1","reference":null},"liability":"","products":[`+c.products+`]}`)
	case path == "GET /cloudapi/v6/contracts":
		limit := ""
		if c.ipLimit > 0 {
			limit = fmt.Sprintf(`,"dynamicIpsLimitTotal":%d`, c.ipLimit)
		}
		list(fmt.Sprintf(`{"type":"contract","properties":{"contractNumber":%s,"owner":"user@example.com","status":"BILLABLE","regDomain":"ionos.de","resourceLimits":{"coresPerContract":8,"dynamicIpsProvisioned":%d%s}}}`, c.contract, c.ipsUsed, limit))
	case path == "GET /cloudapi/v6/locations":
		list(`{"id":"de/fra","type":"location","properties":{"name":"frankfurt","features":["ssd"]}},{"id":"de/fra/2","type":"location","properties":{"name":"frankfurt","metroRegion":"de/fra"}},
			{"id":"us/las","type":"location","properties":{"name":"lasvegas"}},{"id":"gb/lhr","type":"location","properties":{"name":"london"}}`)
	case path == "GET /cloudapi/v6/templates":
		list(`{"id":"` + ionosBasic + `","type":"template","properties":{"name":"Basic Cube XS","cores":1,"ram":2048,"storageSize":60,"category":"Basic"}},
			{"id":"` + ionosMemory + `","type":"template","properties":{"name":"Memory Cube S","cores":2,"ram":8192,"storageSize":120,"category":"Memory"}},
			{"id":"3","type":"template","properties":{"name":"Cubes XS","cores":1,"ram":1024,"storageSize":30,"category":"Old"}},
			{"id":"4","type":"template","properties":{"name":"Basic Cube XL","cores":16,"ram":32768,"storageSize":960,"category":"Basic"}},
			{"id":"5","type":"template","properties":{"name":"H200 - S","cores":15,"ram":273408,"storageSize":1024,"category":"GPU","gpus":[{"name":"H200"}]}}`)
	case path == "GET /cloudapi/v6/images":
		image := func(id, name, alias, at, kind, cloud, made string) string {
			return fmt.Sprintf(`{"id":%q,"type":"image","metadata":{"createdDate":%q,"state":"AVAILABLE"},"properties":{"name":%q,"location":%q,"imageType":%q,"licenceType":"LINUX","cloudInit":%q,"public":true,"imageAliases":[%s],"requiredFeatures":[]}}`, id, made, name, at, kind, cloud, alias)
		}
		list(strings.Join([]string{
			image("old", "Ubuntu-24.04-LTS-server-2026-10-01", ``, "de/fra", "HDD", "V1", "2026-10-01T14:34:09.809Z"),
			image(ionosUbuntu, "Ubuntu-24.04-LTS-server-2026-12-01", `"ubuntu:latest","ubuntu:24.04"`, "de/fra", "HDD", "V1", "2026-12-01T14:34:09.809Z"),
			image("disc", "ubuntu-26.04-live-server-amd64.iso", `"ubuntu:26.04_iso"`, "de/fra", "CDROM", "NONE", "2026-12-02T14:34:09.809Z"),
			image("deb", "Debian-13-server", `"debian:latest"`, "gb/lhr", "HDD", "V1", "2026-12-01T14:34:09.809Z"),
			image("vegas", "Debian-13-server", ``, "us/las", "HDD", "V1", "2026-12-01T14:34:09.809Z"),
		}, ","))
	case path == "GET /cloudapi/v6/requests":
		var items []string
		for _, q := range c.log {
			ask := r.URL.Query()
			if (ask.Get("filter.status") == "" || ask.Get("filter.status") == q.status) && strings.Contains(q.method, ask.Get("filter.method")) && strings.Contains(q.url, ask.Get("filter.url")) {
				items = append(items, fmt.Sprintf(`{"id":%q,"type":"request","metadata":{"createdDate":%q},"properties":{"method":%q,"url":%q}}`, q.id, q.made, q.method, q.url))
			}
		}
		list(strings.Join(items, ","))
	case strings.HasPrefix(path, "GET /cloudapi/v6/requests/") && strings.HasSuffix(path, "/status"):
		for _, q := range c.log {
			if strings.Contains(path, "/"+q.id+"/") {
				ionosSay(w, 200, map[string]any{"id": q.id + "/status", "type": "request-status", "metadata": map[string]any{"status": q.status, "message": q.words}})
				return
			}
		}
		c.no(w, 404, "309", "Resource does not exist")
	case path == "GET /cloudapi/v6/datacenters":
		c.list(w, r, depth)
	case path == "POST /cloudapi/v6/datacenters":
		c.newCenter(w, body)
	case at != nil:
		i := slices.IndexFunc(c.centers, func(d *ionosCopyCenter) bool { return d.id == at[1] })
		if i < 0 || c.noBilling || c.contract != "31805900" {
			c.no(w, 404, "309", "Resource does not exist")
			return
		}
		d := c.centers[i]
		switch {
		case r.Method == "GET" && at[2] == "":
			if d.waiting != nil {
				if c.queued--; c.queued == 0 {
					d.servers, d.waiting, c.log[0].status = append(d.servers, d.waiting), nil, "DONE"
				}
			}
			if n, ok := c.gone[d.id]; ok {
				if c.gone[d.id]--; n == 0 {
					c.centers = slices.Delete(c.centers, i, i+1)
				}
			}
			ionosSay(w, 200, d.show(depth))
			d.busy = max(0, d.busy-1)
		case r.Method == "DELETE" && at[2] == "":
			if _, ok := c.gone[d.id]; ok && c.busyNo {
				c.no(w, 422, "100", "the data center is being deleted")
				return
			}
			if c.stuck != "" {
				c.asked(w, "DELETE", r.URL.Path, "FAILED", c.stuck)
			} else {
				c.asked(w, "DELETE", r.URL.Path, "RUNNING", "")
				d.busy, c.gone[d.id] = 9, 2
			}
			w.WriteHeader(202)
		case r.Method == "POST" && at[2] != "":
			c.newServer(w, d, body)
		default:
			c.no(w, 405, "1", "Method not allowed")
		}
	default:
		c.t.Errorf("the API knows no %s", path)
		c.no(w, 404, "309", "Resource does not exist")
	}
}

func (c *ionosCopy) list(w http.ResponseWriter, r *http.Request, depth int) {
	offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
	limit, err := strconv.Atoi(r.URL.Query().Get("limit"))
	if err != nil {
		limit = 100
	}
	if limit > 10000 {
		c.no(w, 422, "100", "limit is out of range")
		return
	}
	if c.most > 0 {
		limit = min(limit, c.most)
	}
	items := []any{}
	for i := offset; i < min(offset+limit, len(c.centers)); i++ {
		items = append(items, c.centers[i].show(depth-1))
	}
	links := map[string]any{}
	if offset+limit < len(c.centers) {
		links["next"] = "https://api.ionos.com/cloudapi/v6/datacenters?more"
	}
	ionosSay(w, 200, map[string]any{"id": "datacenters", "type": "collection", "items": items, "offset": offset, "limit": limit, "_links": links})
}

func (c *ionosCopy) newCenter(w http.ResponseWriter, body map[string]any) {
	props, _ := body["properties"].(map[string]any)
	if props["location"] == nil {
		c.no(w, 422, "100", "[(root).properties.location] Attribute is required")
		return
	}
	d := &ionosCopyCenter{id: c.id(), made: "2026-12-25T10:00:00.000Z", busy: 2, props: props}
	entities, _ := body["entities"].(map[string]any)
	for i, l := range ionosCopyItems(entities, "lans") {
		l["id"] = strconv.Itoa(i + 7) // the documentation does not say that it is 1
		d.lans = append(d.lans, l)
	}
	c.centers = append(c.centers, d)
	c.asked(w, "POST", "/cloudapi/v6/datacenters", "RUNNING", "")
	ionosSay(w, 202, d.show(0))
}

func ionosCopyItems(entities map[string]any, kind string) (out []map[string]any) {
	list, _ := entities[kind].(map[string]any)
	items, _ := list["items"].([]any)
	for _, i := range items {
		out = append(out, i.(map[string]any))
	}
	return out
}

func (c *ionosCopy) newServer(w http.ResponseWriter, d *ionosCopyCenter, body map[string]any) {
	bad := func(said string) { c.no(w, 422, "100", said) }
	props, _ := body["properties"].(map[string]any)
	entities, _ := body["entities"].(map[string]any)
	volumes, nics := ionosCopyItems(entities, "volumes"), ionosCopyItems(entities, "nics")
	switch {
	case d.busy > 0:
		bad("the data center is not provisioned yet")
		return
	case c.refuse != "":
		bad(c.refuse)
		return
	case props["type"] != "CUBE" || props["templateUuid"] != ionosBasic && props["templateUuid"] != ionosMemory:
		bad("[(root).properties.templateUuid] unknown template")
		return
	case props["cores"] != nil || props["ram"] != nil || props["cpuFamily"] != nil:
		bad("cores, ram and cpuFamily must not be given for a CUBE")
		return
	case len(volumes) != 1 || len(nics) != 1:
		bad("a CUBE needs one direct attached storage")
		return
	}
	v, _ := volumes[0]["properties"].(map[string]any)
	n, _ := nics[0]["properties"].(map[string]any)
	if v["type"] != "DAS" || v["size"] != nil || v["image"] != ionosUbuntu || v["sshKeys"] == nil && v["imagePassword"] == nil {
		bad(fmt.Sprintf("volume %v", v))
		return
	}
	lan := slices.IndexFunc(d.lans, func(l map[string]any) bool { return l["id"] == fmt.Sprint(n["lan"]) })
	if lan < 0 {
		bad("[(root).entities.nics.items.[0].properties.lan] no such LAN")
		return
	}
	d.busy = 3
	s := &ionosCopyServer{id: c.id(), made: "2026-12-25T10:01:00.000Z", props: props, volumes: volumes, nics: nics}
	volumes[0]["id"], nics[0]["id"] = c.id(), c.id()
	path := "/cloudapi/v6/datacenters/" + d.id + "/servers"
	switch {
	case c.fail != "":
		c.asked(w, "POST", path, "FAILED", c.fail)
	case c.queued > 0:
		d.busy, d.waiting = 0, s
		c.asked(w, "POST", path, "QUEUED", "")
	default:
		c.asked(w, "POST", path, "DONE", "")
		d.servers = append(d.servers, s)
	}
	ionosSay(w, 202, map[string]any{"id": s.id, "type": "server", "metadata": map[string]any{"state": "BUSY"}, "properties": props})
}

// show leaves out what depth does not reach, as the documentation says: 0 the thing itself, 1 references to its
// children, 2 the children, and so on. Below 0 it is itself only a reference.
func (d *ionosCopyCenter) show(depth int) map[string]any {
	state := "AVAILABLE"
	if d.busy > 0 {
		state = "BUSY"
	}
	out := map[string]any{"id": d.id, "type": "datacenter"}
	if depth < 0 {
		return out
	}
	out["metadata"], out["properties"] = map[string]any{"state": state, "createdDate": d.made}, d.props
	if depth == 0 {
		return out
	}
	lans, servers, volumes, balancers := []any{}, []any{}, []any{}, []any{}
	for _, v := range d.volumes {
		volumes = append(volumes, v)
	}
	if d.balancer {
		balancers = append(balancers, map[string]any{"id": "balancer"})
	}
	for _, l := range d.lans {
		if depth < 2 {
			l = map[string]any{"id": l["id"]}
		}
		lans = append(lans, l)
	}
	for _, s := range d.servers {
		for _, v := range s.volumes {
			volumes = append(volumes, v)
		}
		one := map[string]any{"id": s.id, "type": "server"}
		if depth >= 2 {
			props := map[string]any{"name": s.props["name"], "vmState": "RUNNING"}
			if d.busy > 0 {
				props["vmState"] = nil
			}
			one["metadata"], one["properties"] = map[string]any{"state": state, "createdDate": s.made}, props
		}
		if depth >= 4 {
			ips := []string{"203.0.113.7"}
			if d.busy > 1 {
				ips = nil
			}
			one["entities"] = map[string]any{"volumes": map[string]any{"items": s.volumes}, "nics": map[string]any{"items": []any{map[string]any{"id": "nic", "properties": map[string]any{"ips": ips, "dhcp": true}}}}}
		}
		servers = append(servers, one)
	}
	out["entities"] = map[string]any{"lans": map[string]any{"items": lans}, "servers": map[string]any{"items": servers},
		"volumes": map[string]any{"items": volumes}, "networkloadbalancers": map[string]any{"items": balancers}}
	return out
}

var ionosTrial = trial{
	kind: ionos, good: key{"token": ionosToken}, wrong: key{"token": "eyJ0eXAi-wrong"},
	serve: func(t *testing.T) replica { return newIonosCopy(t) },
}

func ionosOpen(t *testing.T, c *ionosCopy, front func(http.Handler) http.Handler) company {
	t.Helper()
	var h http.Handler = c
	if front != nil {
		h = front(c)
	}
	s := httptest.NewServer(h)
	t.Cleanup(s.Close)
	out, err := ionos.open(ionosTrial.good, s.URL, client())
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func ionosCode(err error) string {
	var told *core.Error
	if errors.As(err, &told) {
		return told.Code
	}
	return fmt.Sprint(err)
}

func TestIonos(t *testing.T) { ionosTrial.run(t) }

func TestIonosOffers(t *testing.T) {
	r := newIonosCopy(t)
	c := ionosOpen(t, r, nil)
	o, err := c.offers(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	o.tidy()
	// Basic Cube XL has no price in this account, "Cubes XS" is withdrawn, and Las Vegas has no Cubes.
	if len(o.Sizes) != 2 || len(o.Places) != 3 || len(o.Systems) != 2 || o.Currency != "EUR" {
		t.Fatalf("%+v", o)
	}
	if s := o.Sizes[0]; s.Name != "Basic Cube XS" || s.Cores != 1 || s.Memory != 2*gb || s.Disk != 60*gb || s.Prices["de/fra"] != (Price{Month: "5.11", Hour: "0.007"}) {
		t.Errorf("%+v", s)
	}
	if p := o.Places; p[0] != (Place{"de/fra", "Frankfurt", "DE"}) || p[1] != (Place{"de/fra/2", "Frankfurt 2", "DE"}) || p[2] != (Place{"gb/lhr", "London", "GB"}) {
		t.Errorf("%+v", p)
	}
	r.products = ionosProductJSON("CUBES2200", "1h of IONOS Cloud Cubes Basic S", "1hour", "0.013") + "," + ionosProductJSON("CUBES2100", "1h of IONOS Cloud Cubes Basic XS", "1hour", "0.007")
	if o, err := c.offers(t.Context()); err != nil || len(o.Sizes) != 1 || o.Sizes[0].Prices["de/fra"].Hour != "0.007" {
		t.Errorf("the same words in another order: %+v %v", o.Sizes, err)
	}
	r.products = ionosProductJSON("CUBES2100", "1h of IONOS Cloud Basic Cube XS", "30days", "5.00")
	if _, err := c.offers(t.Context()); ionosCode(err) != "no_prices" {
		t.Errorf("a price in another unit: %v", err)
	}
	r.noBilling = true
	if err := c.check(t.Context()); ionosCode(err) != "key_rights" {
		t.Errorf("no right to see prices: %v", err)
	}
}

func TestIonosPages(t *testing.T) {
	r := newIonosCopy(t)
	r.most = 2
	for i := range 7 {
		r.centers = append(r.centers, &ionosCopyCenter{id: r.id(), props: map[string]any{"location": "de/fra", "description": "m-" + strconv.Itoa(i/6)}})
	}
	c := ionosOpen(t, r, nil)
	if all, err := c.find(t.Context(), "m-1"); err != nil || len(all) != 1 {
		t.Errorf("%+v %v", all, err)
	}
	if all, err := c.find(t.Context(), "m-0"); err != nil || len(all) != 6 {
		t.Errorf("%+v %v", all, err)
	}
}

// Whatever keeps a server from being ordered, no data center stays behind.
func TestIonosBreaksOff(t *testing.T) {
	const words = "The attribute 'cores' exceeds the limit of your contract"
	w := ordered
	w.Place, w.Size, w.System = "de/fra", ionosBasic, "ubuntu-24.04"
	for name, x := range map[string]struct {
		set  func(*ionosCopy)
		lose string // the answer to this request is lost
		want string
	}{
		"limit":      {set: func(c *ionosCopy) { c.refuse = words }, want: "account_limit"},
		"refused":    {set: func(c *ionosCopy) { c.refuse = "not supported in this location" }, want: "company_refused"},
		"no address": {set: func(c *ionosCopy) { c.ipLimit, c.ipsUsed = 10, 10 }, want: "account_limit"},
		"lost":       {lose: "/cloudapi/v6/datacenters", want: "company_away"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newIonosCopy(t)
			if x.set != nil {
				x.set(r)
			}
			c := ionosOpen(t, r, func(next http.Handler) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
					if q.Method == "POST" && q.URL.Path == x.lose {
						next.ServeHTTP(httptest.NewRecorder(), q)
						panic(http.ErrAbortHandler)
					}
					next.ServeHTTP(w, q)
				})
			})
			if _, err := c.create(t.Context(), w); ionosCode(err) != x.want {
				t.Errorf("%v, want %s", err, x.want)
			}
			if len(r.centers) > 0 || len(r.costs()) > 0 {
				t.Errorf("left behind: %d %v", len(r.centers), r.costs())
			}
		})
	}
	w.Place = "gb/lhr"
	r := newIonosCopy(t)
	if _, err := ionosOpen(t, r, nil).create(t.Context(), w); ionosCode(err) != "no_system" || r.n > 0 {
		t.Errorf("a system that is not there: %v", err)
	}
}

// IONOS accepts an order and fails afterwards; the words are those of its documentation.
func TestIonosFailsLater(t *testing.T) {
	for words, want := range map[string]string{
		"[VDC-5-234] Could not allocate physical resources for the datacenter  because [VDC-5-1234] You cannot allocate the requested public IPs, since your personal limit of 10 dynamic public IPs would be exhausted.": "account_limit",
		"[VDC-5-234] Could not allocate physical resources for the datacenter": "company_refused",
	} {
		r := newIonosCopy(t)
		r.fail = words
		c := ionosOpen(t, r, nil)
		w := ordered
		w.Place, w.Size, w.System = "de/fra", ionosBasic, "ubuntu-24.04"
		m, err := c.create(t.Context(), w)
		if err != nil {
			t.Fatal(err)
		}
		for range 9 {
			if _, err = c.look(t.Context(), m.ID); err != nil {
				break
			}
		}
		if ionosCode(err) != want {
			t.Errorf("%v, want %s", err, want)
		}
		if err := c.remove(t.Context(), m.ID); err != nil || len(r.centers) > 0 {
			t.Errorf("%v, left %d", err, len(r.centers))
		}
	}
}

// ionosOrdered opens a server and returns how to go on with it.
func ionosOrdered(t *testing.T) (*ionosCopy, company, machine) {
	t.Helper()
	r := newIonosCopy(t)
	c := ionosOpen(t, r, nil)
	m, err := c.create(t.Context(), ionosTrial.wish(t, c))
	if err != nil {
		t.Fatal(err)
	}
	for range 5 {
		if m, err = c.look(t.Context(), m.ID); err != nil {
			t.Fatal(err)
		}
	}
	return r, c, m
}

// What somebody else put into the data center must not go with our server, also when ours is gone already.
func TestIonosSparesOthers(t *testing.T) {
	theirs := &ionosCopyServer{id: "theirs", made: "2026-12-26T10:00:00.000Z", props: map[string]any{"name": "theirs"}}
	for name, put := range map[string]func(*ionosCopyCenter){
		"beside ours":     func(d *ionosCopyCenter) { d.servers = append(d.servers, theirs) },
		"instead of ours": func(d *ionosCopyCenter) { d.servers = []*ionosCopyServer{theirs} },
		"a disk":          func(d *ionosCopyCenter) { d.volumes = append(d.volumes, map[string]any{"id": "theirs"}) },
		"a load balancer": func(d *ionosCopyCenter) { d.balancer = true },
		"a disk on ours": func(d *ionosCopyCenter) {
			d.servers[0].volumes = append(d.servers[0].volumes, map[string]any{"id": "theirs", "properties": map[string]any{"name": "data"}})
		},
	} {
		t.Run(name, func(t *testing.T) {
			r, c, m := ionosOrdered(t)
			put(r.centers[0])
			if err := c.remove(t.Context(), m.ID); ionosCode(err) != "company_shared" || len(r.centers) != 1 || len(r.gone) > 0 {
				t.Errorf("%v", err)
			}
			if name != "instead of ours" {
				return
			}
			if m, err := c.look(t.Context(), m.ID); !errors.Is(err, errGone) {
				t.Errorf("their server passes for ours: %+v %v", m, err)
			}
		})
	}
}

// "Not found" is also what a token hears that may not see the server any more. It goes on costing money.
func TestIonosHidden(t *testing.T) {
	for name, hide := range map[string]func(*ionosCopy){
		"no administrator": func(c *ionosCopy) { c.noBilling = true },
		"other contract":   func(c *ionosCopy) { c.contract = "31805901" },
	} {
		r, c, m := ionosOrdered(t)
		hide(r)
		if err := c.remove(t.Context(), m.ID); ionosCode(err) != "key_rights" {
			t.Errorf("%s: remove says %v", name, err)
		}
		if _, err := c.look(t.Context(), m.ID); ionosCode(err) != "key_rights" {
			t.Errorf("%s: look says %v", name, err)
		}
	}
}

// IONOS puts an order into a queue. As long as it waits there, it is not lost.
func TestIonosQueued(t *testing.T) {
	r := newIonosCopy(t)
	r.queued = 4
	c := ionosOpen(t, r, nil)
	m, err := c.create(t.Context(), ionosTrial.wish(t, c))
	for range 9 {
		if err == nil && !m.Running {
			m, err = c.look(t.Context(), m.ID)
		}
	}
	if err != nil || !m.Running {
		t.Errorf("%+v %v", m, err)
	}
	r.centers[0].servers = nil // somebody deleted it there
	if _, err := c.look(t.Context(), m.ID); !errors.Is(err, errGone) {
		t.Errorf("a server that was deleted there: %v", err)
	}
	if err := c.remove(t.Context(), m.ID); err != nil || len(r.centers) > 0 {
		t.Errorf("its empty data center: %v", err)
	}
}

func TestIonosRemoveBreaksOff(t *testing.T) {
	r, c, m := ionosOrdered(t)
	r.stuck = "[VDC-5-1] The volume is locked"
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := c.remove(ctx, m.ID); ionosCode(err) != "company_refused" || !strings.Contains(err.Error(), r.stuck) {
		t.Errorf("a deletion that failed: %v", err)
	}
	r.stuck, r.busyNo = "", true
	stop, end := context.WithCancel(t.Context())
	early := ionosOpen(t, r, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
			next.ServeHTTP(w, q)
			if q.Method == "DELETE" {
				end()
			}
		})
	})
	if err := early.remove(stop, m.ID); err == nil {
		t.Fatal("it says gone although nobody waited")
	}
	if err := c.remove(t.Context(), m.ID); err != nil || len(r.centers) > 0 {
		t.Errorf("asked again: %v", err)
	}
}
