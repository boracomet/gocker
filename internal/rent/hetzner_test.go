package rent

import (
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

	"github.com/boracomet/gocker/internal/core"
)

const (
	hetznerGood = "LRK9DAWQ1ZAEFSrCNEEzLCUwhYX1U3g7wMg4dTlkkDC96fyDuyJ39nVbVjCKSDfj"
	hetznerRead = "READ9DAWQ1ZAEFSrCNEEzLCUwhYX1U3g7wMg4dTlkkDC96fyDuyJ39nVbVjCKSDf"
)

type obj = map[string]any

// hetznerCopy answers as https://docs.hetzner.cloud/cloud.spec.json describes it.
type hetznerCopy struct {
	t       *testing.T
	mu      sync.Mutex
	next    int64
	lists   map[string][]obj // by the name of the list: servers, primary_ips, volumes, ...
	actions map[int64]obj
	ends    map[int64]func() // what is done when an action has ended
	asked   int
	due     map[int64]int        // the number of the request at which an action ends
	refuse  map[string][3]string // "POST /servers" → status, code, message
	ties    bool                 // addresses that come with a server go with it by themselves; the documentation leaves that open
	full    bool                 // a new server vanishes again, because no place was found for it
	rival   func()               // runs once before an SSH key is made
}

func newHetznerCopy(t *testing.T) *hetznerCopy {
	c := &hetznerCopy{t: t, next: 100, lists: map[string][]obj{}, actions: map[int64]obj{}, ends: map[int64]func(){}, due: map[int64]int{}, refuse: map[string][3]string{}}
	for i, l := range [][3]string{{"fsn1", "DE", "Falkenstein"}, {"ash", "US", "Ashburn, VA"}, {"sin", "SG", "Singapore"}} {
		c.lists["locations"] = append(c.lists["locations"], obj{"id": i + 1, "name": l[0], "description": l[2] + " DC Park 1", "country": l[1], "city": l[2], "latitude": 50.47612, "longitude": 12.370071, "network_zone": "eu-central"})
	}
	over := obj{"unavailable_after": "2026-09-01T00:00:00Z", "announced": "2026-06-01T00:00:00Z"}
	at := func(name string, available bool, deprecation any) obj {
		return obj{"id": 1, "name": name, "deprecation": deprecation, "recommended": false, "available": available}
	}
	size := func(name, cpu, arch string, cores int, memory, disk float64, net, hour string, where ...obj) {
		prices := []obj{}
		for _, p := range []string{"fsn1", "ash", "sin"} {
			prices = append(prices, obj{"location": p, "price_hourly": hetznerMoney(hour), "price_monthly": hetznerMoney(net), "included_traffic": 654321, "price_per_tb_traffic": hetznerMoney("1.0000")})
		}
		c.lists["server_types"] = append(c.lists["server_types"], obj{"id": c.id(), "name": name, "description": strings.ToUpper(name), "cores": cores, "memory": memory, "disk": disk, "prices": prices,
			"storage_type": "local", "cpu_type": cpu, "category": "Shared vCPU", "architecture": arch, "deprecation": nil, "locations": where})
	}
	size("cpx11", "shared", "x86", 2, 2, 40, "1.0000", "0.0010", at("fsn1", true, over), at("ash", true, over))
	size("cx23", "shared", "x86", 2, 4, 40, "3.4900000000", "0.0056000000", at("fsn1", true, nil), at("ash", false, nil))
	size("cax11", "shared", "arm", 2, 4, 40, "3.7900", "0.0060", at("fsn1", true, nil))
	size("ccx13", "dedicated", "x86", 2, 8, 80, "12.4900", "0.0200", at("ash", true, nil), at("sin", true, nil))
	for _, i := range [][4]string{{"ubuntu-24.04", "ubuntu", "24.04", "x86 arm"}, {"ubuntu-26.04", "ubuntu", "26.04", "x86 arm"}, {"debian-13", "debian", "13", "x86 arm"}, {"debian-12", "debian", "12", "x86"}, {"fedora-45", "fedora", "45", "x86 arm"}} {
		for arch := range strings.FieldsSeq(i[3]) {
			c.lists["images"] = append(c.lists["images"], c.image("system", i[0], i[1], i[2], arch, nil))
		}
	}
	return c
}

func hetznerMoney(net string) obj { return obj{"net": net, "gross": "9" + net} }

func (c *hetznerCopy) id() int64 { c.next++; return c.next }

func (c *hetznerCopy) image(kind string, name any, flavor, version, arch string, from any) obj {
	return obj{"id": c.id(), "type": kind, "status": "available", "name": name, "description": "Standard 64 bit", "image_size": nil, "disk_size": 10, "created": "2016-01-30T23:55:00Z", "created_from": from,
		"bound_to": nil, "os_flavor": flavor, "os_version": version, "rapid_deploy": true, "protection": obj{"delete": false}, "deprecation": nil, "deleted": nil, "labels": obj{}, "architecture": arch}
}

// add puts something into the account that costs money, as a person would do it in the console.
func (c *hetznerCopy) add(what string, server any, labels obj) obj {
	x := obj{"id": c.id(), "name": fmt.Sprint(what, c.next), "labels": labels, "protection": obj{"delete": false}, "created": "2016-01-30T21:55:00Z"}
	switch what {
	case "volumes":
		x["server"], x["assignee"], x["size"], x["status"] = server, nil, 42, "available"
		if server != nil {
			x["assignee"] = obj{"id": server, "type": "server"}
		}
	case "floating_ips":
		x["server"], x["ip"], x["type"] = server, "131.232.99.1", "ipv4"
	case "images":
		x = c.image("snapshot", nil, "ubuntu", "24.04", "x86", obj{"id": server, "name": "Server"})
		x["labels"] = labels
	}
	c.lists[what] = append(c.lists[what], x)
	return x
}

func (c *hetznerCopy) byID(what string, id any) obj {
	for _, x := range c.lists[what] {
		if fmt.Sprint(x["id"]) == fmt.Sprint(id) {
			return x
		}
	}
	return nil
}

func (c *hetznerCopy) drop(what string, gone func(obj) bool) {
	c.lists[what] = slices.DeleteFunc(c.lists[what], gone)
}

func (c *hetznerCopy) act(command string, requests int, end func()) obj {
	a := obj{"id": c.id(), "command": command, "status": "running", "progress": 0, "started": "2016-01-30T23:55:00Z", "finished": nil, "resources": []obj{}, "error": nil}
	c.actions[a["id"].(int64)], c.ends[a["id"].(int64)] = a, end
	c.due[a["id"].(int64)] = c.asked + requests
	return a
}

func (c *hetznerCopy) orders(r *http.Request) bool {
	return r.Method == "POST" && r.URL.Path == "/servers"
}

func (c *hetznerCopy) costs() (out []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, what := range []string{"servers", "primary_ips", "floating_ips", "volumes", "images"} {
		for _, x := range c.lists[what] {
			if x["type"] != "system" && x["type"] != "ipv6" {
				out = append(out, fmt.Sprint(what, " ", x["id"]))
			}
		}
	}
	return out
}

func (c *hetznerCopy) got(t *testing.T, w wish) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.lists["servers"]) != 1 {
		t.Fatalf("servers: %v", c.lists["servers"])
	}
	s := c.lists["servers"][0]
	if s["name"] != w.Name || s["user_data"] != w.Script || s["authorized_keys"] != w.Key || s["location"].(obj)["name"] != w.Place ||
		s["server_type"].(obj)["name"] != w.Size || s["image"].(obj)["name"] != w.System {
		t.Errorf("not what was ordered: %v", s)
	}
	if s["labels"].(map[string]string)["gocker"] != w.Mark {
		t.Errorf("labels: %v", s["labels"])
	}
}

func (c *hetznerCopy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	defer c.mu.Unlock()
	answer := func(status int, x any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		if x != nil {
			_ = json.NewEncoder(w).Encode(x)
		}
	}
	no := func(status int, code, message string) {
		answer(status, obj{"error": obj{"code": code, "message": message, "details": nil}})
	}
	// Actions go on while others ask. A new server stays locked for longer than remove needs to look around.
	c.asked++
	for id, a := range c.actions {
		if a["status"] == "running" {
			if c.asked >= c.due[id] {
				a["status"], a["progress"], a["finished"] = "success", 100, "2016-01-30T23:56:00Z"
				if c.ends[id] != nil {
					c.ends[id]()
				}
			}
		}
	}
	token := r.Header.Get("Authorization")
	if token != "Bearer "+hetznerGood && token != "Bearer "+hetznerRead {
		no(401, "unauthorized", "unable to authenticate")
		return
	}
	if token == "Bearer "+hetznerRead && r.Method != "GET" {
		no(403, "forbidden", "token is only allowed to perform GET requests")
		return
	}
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	what := parts[0]
	if x, ok := c.refuse[r.Method+" /"+what]; ok {
		status, _ := strconv.Atoi(x[0])
		no(status, x[1], x[2])
		return
	}
	one := map[string]string{"servers": "server", "ssh_keys": "ssh_key", "primary_ips": "primary_ip", "floating_ips": "floating_ip", "volumes": "volume", "images": "image"}[what]
	switch {
	case r.Method == "GET" && r.URL.Path == "/pricing":
		ips := func(v4, v6 string) []obj {
			out := []obj{}
			for kind, net := range map[string]string{"ipv4": v4, "ipv6": v6} {
				prices := []obj{}
				for _, l := range []string{"fsn1", "ash"} { // Singapore is missing on purpose
					prices = append(prices, obj{"location": l, "price_hourly": hetznerMoney("0.0008"), "price_monthly": hetznerMoney(net)})
				}
				out = append(out, obj{"type": kind, "prices": prices})
			}
			return out
		}
		answer(200, obj{"pricing": obj{"currency": "EUR", "vat_rate": "19.00", "primary_ips": ips("0.5000", "0.0000"), "server_backup": obj{"percentage": "20.00"}}})
	case r.Method == "GET" && what == "actions" && len(parts) == 2:
		id, _ := strconv.ParseInt(parts[1], 10, 64)
		if a := c.actions[id]; a != nil {
			answer(200, obj{"action": a})
			return
		}
		no(404, "not_found", "action not found")
	case r.Method == "GET" && len(parts) == 1 && (one != "" || what == "locations" || what == "server_types"):
		c.list(answer, what, r.URL.Query())
	case r.Method == "POST" && r.URL.Path == "/ssh_keys":
		c.makeKey(r, answer, no)
	case r.Method == "POST" && r.URL.Path == "/servers":
		c.makeServer(r, answer, no)
	case one != "" && len(parts) == 2:
		x := c.byID(what, parts[1])
		switch {
		case x == nil:
			no(404, "not_found", one+" with ID '"+parts[1]+"' not found")
		case r.Method == "GET":
			if what == "servers" {
				x["status"] = map[any]string{"initializing": "starting", "starting": "running", "running": "running"}[x["status"]]
			}
			answer(200, obj{one: x})
		case r.Method == "PUT":
			var in struct {
				Goes *bool `json:"auto_delete"`
			}
			d := json.NewDecoder(r.Body)
			d.DisallowUnknownFields()
			if err := d.Decode(&in); err != nil || in.Goes == nil || what != "primary_ips" {
				c.t.Errorf("changed %s: %v", what, err)
				no(422, "invalid_input", "invalid input")
				return
			}
			if x["protection"].(obj)["delete"] == true {
				no(423, "protected", "resource is protected")
				return
			}
			x["auto_delete"] = *in.Goes
			answer(200, obj{one: x})
		case r.Method == "DELETE" && what == "servers":
			c.delete(x, answer, no)
		case r.Method == "DELETE":
			c.t.Errorf("deleted %s, which create did not make", what)
			no(422, "must_be_unassigned", "must be unassigned")
		default:
			no(405, "method_not_allowed", "method not allowed")
		}
	default:
		c.t.Errorf("no such address: %s %s", r.Method, r.URL)
		no(404, "not_found", "not found")
	}
}

func (c *hetznerCopy) list(answer func(int, any), what string, q url.Values) {
	all := []obj{}
	for _, x := range c.lists[what] {
		fits := true
		for k, v := range q {
			switch k {
			case "page", "per_page":
			case "type", "status":
				fits = fits && slices.Contains(v, fmt.Sprint(x[k]))
			case "label_selector":
				name, value, ok := strings.Cut(v[0], "=")
				if !ok || strings.ContainsAny(v[0], "!,() ") {
					c.t.Errorf("label selector %q", v[0])
				}
				raw, _ := json.Marshal(x["labels"])
				labels := map[string]string{}
				_ = json.Unmarshal(raw, &labels)
				has, there := labels[name]
				fits = fits && there && has == value
			default:
				c.t.Errorf("unknown parameter %s of %s", k, what)
			}
		}
		if fits {
			all = append(all, x)
		}
	}
	page, per := 1, 25
	if n, err := strconv.Atoi(q.Get("page")); err == nil && n > 0 {
		page = n
	}
	if n, err := strconv.Atoi(q.Get("per_page")); err == nil && n > 0 && n <= 50 {
		per = n
	}
	last := max(1, (len(all)+per-1)/per)
	meta := obj{"page": page, "per_page": per, "previous_page": nil, "next_page": nil, "last_page": last, "total_entries": len(all)}
	if page > 1 {
		meta["previous_page"] = page - 1
	}
	if page < last {
		meta["next_page"] = page + 1
	}
	from := min(len(all), (page-1)*per)
	answer(200, obj{what: all[from:min(len(all), from+per)], "meta": obj{"pagination": meta}})
}

func (c *hetznerCopy) makeKey(r *http.Request, answer func(int, any), no func(int, string, string)) {
	var in struct {
		Name   string            `json:"name"`
		Key    string            `json:"public_key"`
		Labels map[string]string `json:"labels"`
	}
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	if err := d.Decode(&in); err != nil || in.Name == "" || in.Key == "" {
		no(422, "invalid_input", "invalid input in fields 'name', 'public_key'")
		return
	}
	if c.rival != nil {
		c.rival()
		c.rival = nil
	}
	for _, k := range c.lists["ssh_keys"] {
		if strings.Fields(k["public_key"].(string))[1] == strings.Fields(in.Key)[1] {
			no(409, "uniqueness_error", "SSH key with the same fingerprint already exists")
			return
		}
		if k["name"] == in.Name {
			no(409, "uniqueness_error", "SSH key with the same name already exists")
			return
		}
	}
	answer(201, obj{"ssh_key": c.sshKey(in.Name, in.Key)})
}

func (c *hetznerCopy) sshKey(name, line string) obj {
	k := obj{"id": c.id(), "name": name, "fingerprint": "b7:2f:30:a0:2f:6c:58:6c:21:04:58:61:ba:06:3b:2f", "public_key": line, "labels": obj{}, "created": "2016-01-30T23:55:00Z"}
	c.lists["ssh_keys"] = append(c.lists["ssh_keys"], k)
	return k
}

var (
	hetznerHost  = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	hetznerLabel = regexp.MustCompile(`^[a-zA-Z0-9]([a-zA-Z0-9._-]{0,61}[a-zA-Z0-9])?$`)
)

func hetznerLabels(l map[string]string) bool {
	for k, v := range l {
		if !hetznerLabel.MatchString(k[strings.Index(k, "/")+1:]) || v != "" && !hetznerLabel.MatchString(v) || strings.HasPrefix(k, "hetzner.cloud/") {
			return false
		}
	}
	return true
}

func (c *hetznerCopy) makeServer(r *http.Request, answer func(int, any), no func(int, string, string)) {
	var in struct {
		Name     string            `json:"name"`
		Location string            `json:"location"`
		Type     string            `json:"server_type"`
		Image    string            `json:"image"`
		Start    *bool             `json:"start_after_create"`
		Keys     []int64           `json:"ssh_keys"`
		Data     string            `json:"user_data"`
		Labels   map[string]string `json:"labels"`
		Net      *struct {
			V4 *bool `json:"enable_ipv4"`
			V6 *bool `json:"enable_ipv6"`
		} `json:"public_net"`
	}
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	if err := d.Decode(&in); err != nil {
		no(422, "invalid_input", err.Error())
		return
	}
	find := func(what, name, arch string) obj {
		for _, x := range c.lists[what] {
			if x["name"] == name && (arch == "" || x["architecture"] == arch) {
				return x
			}
		}
		return nil
	}
	size, place := find("server_types", in.Type, ""), find("locations", in.Location, "")
	if !hetznerHost.MatchString(in.Name) || size == nil || place == nil || !hetznerLabels(in.Labels) || len(in.Data) > 32<<10 {
		no(422, "invalid_input", "invalid input")
		return
	}
	image := find("images", in.Image, size["architecture"].(string))
	if image == nil {
		no(422, "invalid_input", "image not found")
		return
	}
	if find("servers", in.Name, "") != nil {
		no(409, "uniqueness_error", "server name is already used")
		return
	}
	free := false
	for _, l := range size["locations"].([]obj) {
		free = free || l["name"] == in.Location && l["available"] == true
	}
	if !free {
		no(412, "resource_unavailable", "server type is not available for order")
		return
	}
	lines := []string{}
	for _, k := range in.Keys {
		x := c.byID("ssh_keys", k)
		if x == nil {
			no(404, "not_found", "SSH key not found")
			return
		}
		lines = append(lines, x["public_key"].(string))
	}
	id := c.id()
	net := obj{"ipv4": nil, "ipv6": nil, "floating_ips": []int64{}, "firewalls": []obj{}}
	for kind, on := range map[string]bool{"ipv4": in.Net == nil || in.Net.V4 == nil || *in.Net.V4, "ipv6": in.Net == nil || in.Net.V6 == nil || *in.Net.V6} {
		if on {
			ip := c.add("primary_ips", nil, obj{})
			ip["ip"], ip["type"], ip["auto_delete"], ip["assignee_type"], ip["assignee_id"] = map[string]string{"ipv4": "1.2.3.4", "ipv6": "2001:db8::/64"}[kind], kind, c.ties, "server", id
			ip["created"] = "2016-01-30T23:55:01Z"
			net[kind] = obj{"id": ip["id"], "ip": ip["ip"], "blocked": false}
		}
	}
	s := obj{"id": id, "name": in.Name, "status": "initializing", "created": "2016-01-30T23:55:00Z", "public_net": net, "private_net": []obj{}, "server_type": size, "location": place, "image": image,
		"locked": true, "protection": obj{"delete": false, "rebuild": false}, "labels": in.Labels, "volumes": []int64{}, "user_data": in.Data, "authorized_keys": strings.Join(lines, "\n")}
	c.lists["servers"] = append(c.lists["servers"], s)
	var password any
	if len(lines) == 0 {
		password = "YItygq1v3GYjjMomLaKc"
	}
	made := c.act("create_server", 60, func() { s["locked"] = false })
	if c.full {
		made = c.act("create_server", 5, func() { c.vanish(s) })
	}
	answer(201, obj{"server": s, "action": made, "next_actions": []obj{}, "root_password": password})
}

func (c *hetznerCopy) delete(x obj, answer func(int, any), no func(int, string, string)) {
	safe := x["protection"].(obj)["delete"] == true
	for _, ip := range c.lists["primary_ips"] {
		safe = safe || ip["assignee_id"] == x["id"] && ip["protection"].(obj)["delete"] == true
	}
	switch {
	case safe:
		no(423, "protected", "resource is protected")
	case x["locked"] == true:
		no(423, "locked", "server is locked")
	default:
		c.drop("servers", func(o obj) bool { return o["id"] == x["id"] })
		answer(200, obj{"action": c.act("delete_server", 5, func() { c.vanish(x) })})
	}
}

// vanish is the end of a server. What does not go with it is detached.
func (c *hetznerCopy) vanish(s obj) {
	c.drop("servers", func(o obj) bool { return o["id"] == s["id"] })
	c.drop("images", func(i obj) bool { return i["type"] == "backup" && i["bound_to"] == s["id"] })
	c.drop("primary_ips", func(i obj) bool { return i["assignee_id"] == s["id"] && i["auto_delete"] == true })
	for _, list := range []string{"primary_ips", "floating_ips", "volumes"} {
		for _, o := range c.lists[list] {
			if o["assignee_id"] == s["id"] {
				o["assignee_type"], o["assignee_id"] = "unassigned", nil
			}
			if o["server"] == s["id"] {
				o["server"], o["assignee"] = nil, nil
			}
		}
	}
}

func hetznerTrial(serve func(*testing.T) replica) trial {
	return trial{kind: hetzner, good: key{"token": hetznerGood}, wrong: key{"token": "WRONG9DAWQ1ZAEFSrCNEEzLCUwhYX1U3g7wMg4dTlkkDC96fyDuyJ39nVbVjCKSD"}, serve: serve}
}

func openHetzner(t *testing.T, token string) (company, *hetznerCopy) {
	c, r := hetznerTrial(func(t *testing.T) replica { return newHetznerCopy(t) }).open(t, key{"token": token}, nil)
	return c, r.(*hetznerCopy)
}

func hetznerCode(err error) string {
	var told *core.Error
	if errors.As(err, &told) {
		return told.Code
	}
	return fmt.Sprint(err)
}

func TestHetzner(t *testing.T) {
	hetznerTrial(func(t *testing.T) replica { return newHetznerCopy(t) }).run(t)
	t.Run("Ties", func(t *testing.T) {
		hetznerTrial(func(t *testing.T) replica { c := newHetznerCopy(t); c.ties = true; return c }).run(t)
	})
}

func TestHetznerOffers(t *testing.T) {
	c, _ := openHetzner(t, hetznerRead)
	o, err := c.offers(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	o.tidy()
	got, _ := json.Marshal(o)
	want := `{"currency":"EUR","places":[{"id":"fsn1","name":"Falkenstein","country":"DE"},{"id":"ash","name":"Ashburn, VA","country":"US"}],"sizes":[` +
		`{"id":"cx23","name":"CX23","cores":2,"memory":4294967296,"disk":42949672960,"arch":"amd64","own":false,"prices":{"fsn1":{"month":"3.99","hour":"0.0064"}}},` +
		`{"id":"cax11","name":"CAX11","cores":2,"memory":4294967296,"disk":42949672960,"arch":"arm64","own":false,"prices":{"fsn1":{"month":"4.29","hour":"0.0068"}}},` +
		`{"id":"ccx13","name":"CCX13","cores":2,"memory":8589934592,"disk":85899345920,"arch":"amd64","own":true,"prices":{"ash":{"month":"12.99","hour":"0.0208"}}}],` +
		`"systems":[{"id":"ubuntu-26.04","name":"Ubuntu 26.04"},{"id":"ubuntu-24.04","name":"Ubuntu 24.04"},{"id":"debian-13","name":"Debian 13"}]}`
	if string(got) != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	for _, x := range [][3]string{{"3.4900000000", "0.5000", "3.99"}, {"0.0056000000", "0.0008", "0.0064"}, {"1", "2", "3.00"}, {"0.1", "0.2", "0.30"}, {"3.49", "", ""}} {
		if got := hetznerSum(x[0], x[1]); got != x[2] {
			t.Errorf("%s + %s = %q, want %q", x[0], x[1], got, x[2])
		}
	}
}

func TestHetznerPages(t *testing.T) {
	c, r := openHetzner(t, hetznerGood)
	r.sshKey("mine", strings.Replace(ordered.Key, " gocker", " me@home", 1)) // the newest of many
	r.lists["ssh_keys"] = append(slices.Repeat([]obj{{"id": 1, "name": "other", "public_key": "ssh-rsa AAAAother"}}, 70), r.lists["ssh_keys"]...)
	w := ordered
	w.Place, w.Size, w.System = "fsn1", "cx23", "ubuntu-24.04"
	want := map[string]bool{}
	for i := range 120 {
		w.Name = fmt.Sprint("shop-", i)
		w.Mark = map[bool]string{true: "gocker-many", false: ordered.Mark}[i%2 == 0]
		m, err := c.create(t.Context(), w)
		if err != nil {
			t.Fatal(err)
		}
		if i%2 == 0 {
			want[m.ID] = true
		}
	}
	if n := len(r.lists["ssh_keys"]); n != 71 {
		t.Errorf("%d SSH keys", n)
	}
	all, err := c.find(t.Context(), "gocker-many")
	if err != nil || len(all) != 60 {
		t.Fatalf("%d servers, %v", len(all), err)
	}
	for _, m := range all {
		if !want[m.ID] {
			t.Errorf("%s has another mark", m.ID)
		}
	}
}

func TestHetznerRefusals(t *testing.T) {
	c, _ := openHetzner(t, hetznerRead)
	if err := c.check(t.Context()); hetznerCode(err) != "key_rights" {
		t.Errorf("a token that may only read: %v", err)
	}
	for _, x := range [][4]string{
		{"412", "resource_unavailable", "server type is currently unavailable", "sold_out"},
		{"422", "placement_error", "error during placement", "sold_out"},
		{"403", "resource_limit_exceeded", "project limit exceeded", "account_limit"},
		{"403", "forbidden", "insufficient permissions", "key_rights"},
		{"403", "maintenance", "under maintenance", "company_away"},
		{"409", "uniqueness_error", "server name is already used", "company_refused"},
		{"429", "rate_limit_exceeded", "limit reached", "company_away"},
	} {
		c, r := openHetzner(t, hetznerGood)
		r.refuse["POST /servers"] = [3]string(x[:3])
		w := ordered
		w.Place, w.Size, w.System = "fsn1", "cx23", "ubuntu-24.04"
		_, err := c.create(t.Context(), w)
		if hetznerCode(err) != x[3] || strings.Contains(err.Error(), hetznerGood) {
			t.Errorf("%s: %v, want %s", x[1], err, x[3])
		}
		if left := r.costs(); len(left) > 0 {
			t.Errorf("%s left %v", x[1], left)
		}
		// The order goes on later, and the SSH key from the first try is no obstacle.
		delete(r.refuse, "POST /servers")
		if _, err := c.create(t.Context(), w); err != nil {
			t.Errorf("after %s: %v", x[1], err)
		}
	}
	c, _ = openHetzner(t, hetznerGood)
	w := ordered
	w.Place, w.Size, w.System = "ash", "cx23", "ubuntu-24.04"
	if _, err := c.create(t.Context(), w); hetznerCode(err) != "sold_out" {
		t.Errorf("sold out there: %v", err)
	}
}

func TestHetznerTwoOrdersAtOnce(t *testing.T) {
	c, r := openHetzner(t, hetznerGood)
	r.rival = func() { r.sshKey("gocker-first", ordered.Key) }
	w := ordered
	w.Place, w.Size, w.System = "fsn1", "cx23", "ubuntu-24.04"
	if _, err := c.create(t.Context(), w); err != nil || len(r.lists["ssh_keys"]) != 1 {
		t.Fatalf("%v, keys %v", err, r.lists["ssh_keys"])
	}
	r.got(t, w)
	if _, err := c.create(t.Context(), w); err == nil || len(r.lists["servers"]) != 1 {
		t.Errorf("the same order opened a second server: %v", err)
	}
}

// ownHetzner opens a server, to which a person then adds things of their own at the company.
func ownHetzner(t *testing.T) (c company, r *hetznerCopy, id string, theirs []string) {
	c, r = openHetzner(t, hetznerGood)
	w := ordered
	w.Place, w.Size, w.System = "fsn1", "cx23", "ubuntu-24.04"
	m, err := c.create(t.Context(), w)
	if err != nil {
		t.Fatal(err)
	}
	n, _ := strconv.ParseInt(m.ID, 10, 64)
	for _, what := range []string{"volumes", "floating_ips", "images"} {
		theirs = append(theirs, fmt.Sprint(what, " ", r.add(what, n, obj{})["id"]), fmt.Sprint(what, " ", r.add(what, nil, obj{})["id"]))
	}
	backup := r.add("images", n, obj{})
	backup["type"], backup["bound_to"] = "backup", n
	return c, r, m.ID, theirs
}

func TestHetznerRemovesOnlyItsOwn(t *testing.T) {
	c, r, id, theirs := ownHetzner(t)
	if err := c.remove(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	slices.Sort(theirs)
	if left := slices.Sorted(slices.Values(r.costs())); !slices.Equal(left, theirs) {
		t.Errorf("left %v, want %v", left, theirs)
	}

	// Somebody gave the server an address of their own, and keeps the one it had.
	c, r, id, theirs = ownHetzner(t)
	server := r.byID("servers", id)
	had := r.lists["primary_ips"][0]
	had["assignee_type"], had["assignee_id"], had["type"] = "unassigned", nil, "ipv4"
	ip := r.add("primary_ips", nil, obj{})
	ip["type"], ip["auto_delete"], ip["assignee_type"], ip["assignee_id"] = "ipv4", false, "server", server["id"]
	if err := c.remove(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	if left := r.costs(); len(left) != len(theirs)+2 {
		t.Errorf("left %v, want both addresses and %v", left, theirs)
	}
}

func TestHetznerRemoveBreaksOff(t *testing.T) {
	for _, step := range []string{"GET /servers", "GET /primary_ips", "PUT /primary_ips", "DELETE /servers", "GET /actions"} {
		c, r := openHetzner(t, hetznerGood)
		r.refuse["PUT /primary_ips"] = [3]string{"503", "unavailable", "service not available"} // so that remove has to do it
		w := ordered
		w.Place, w.Size, w.System = "fsn1", "cx23", "ubuntu-24.04"
		m, err := c.create(t.Context(), w)
		if err != nil {
			t.Fatal(err)
		}
		clear(r.refuse)
		r.refuse[step] = [3]string{"503", "unavailable", "service not available"}
		if err := c.remove(t.Context(), m.ID); hetznerCode(err) != "company_away" {
			t.Errorf("%s: %v", step, err)
		}
		if len(r.costs()) == 0 {
			t.Errorf("%s: nothing left to test", step)
		}
		clear(r.refuse)
		if err := c.remove(t.Context(), m.ID); err != nil {
			t.Errorf("%s, second try: %v", step, err)
		}
		if left := r.costs(); len(left) > 0 {
			t.Errorf("%s: still costs money: %v", step, left)
		}
	}
}

// The company may find no place for a server it has accepted, and then takes it away again.
func TestHetznerVanishes(t *testing.T) {
	c, r := openHetzner(t, hetznerGood)
	r.full = true
	w := ordered
	w.Place, w.Size, w.System = "fsn1", "cx23", "ubuntu-24.04"
	m, err := c.create(t.Context(), w)
	for range 10 {
		if err == nil {
			_, err = c.look(t.Context(), m.ID)
		}
	}
	if !errors.Is(err, errGone) {
		t.Fatal(err)
	}
	if err := c.remove(t.Context(), m.ID); err != nil || len(r.costs()) > 0 {
		t.Errorf("%v, left %v", err, r.costs())
	}
}

func TestHetznerProtected(t *testing.T) {
	for _, what := range []string{"servers", "primary_ips"} {
		c, r, id, theirs := ownHetzner(t)
		before := r.costs()
		for _, x := range r.lists[what] {
			x["protection"].(obj)["delete"] = true
		}
		if err := c.remove(t.Context(), id); hetznerCode(err) != "company_protected" {
			t.Errorf("%s: %v", what, err)
		}
		if after := r.costs(); !slices.Equal(before, after) {
			t.Errorf("%s: deleted half of it: %v", what, after)
		}
		for _, x := range r.lists[what] {
			x["protection"].(obj)["delete"] = false
		}
		if err := c.remove(t.Context(), id); err != nil || len(r.costs()) != len(theirs) {
			t.Errorf("%s: %v, left %v", what, err, r.costs())
		}
	}
}

// Only the company itself may say that a server is gone, and an empty answer is no server.
func TestHetznerStrangeAnswers(t *testing.T) {
	for _, x := range []struct {
		method, path string
		status       int
		body         string
	}{
		{"GET", "/servers/", 404, "<html>not found</html>"}, {"GET", "/servers/", 200, ""}, {"GET", "/servers/", 200, `{"server":{}}`},
		{"POST", "/servers", 201, ""},
	} {
		_, r, id, _ := ownHetzner(t)
		before := r.costs()
		c, _ := hetznerTrial(func(*testing.T) replica { return r }).open(t, key{"token": hetznerGood}, func(http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
				if q.Method == x.method && strings.HasPrefix(q.URL.Path, x.path) {
					w.WriteHeader(x.status)
					_, _ = io.WriteString(w, x.body)
					return
				}
				r.ServeHTTP(w, q)
			})
		})
		if x.method == "POST" {
			if m, err := c.create(t.Context(), ordered); err == nil {
				t.Errorf("a server out of nothing: %+v", m)
			}
			continue
		}
		if _, err := c.look(t.Context(), id); err == nil || errors.Is(err, errGone) {
			t.Errorf("look after %d %q: %v", x.status, x.body, err)
		}
		if err := c.remove(t.Context(), id); err == nil || !slices.Equal(before, r.costs()) {
			t.Errorf("remove after %d %q: %v, left %v", x.status, x.body, err, r.costs())
		}
	}
}

func TestHetznerDeletionFails(t *testing.T) {
	_, r, id, _ := ownHetzner(t)
	front := http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		if q.Method != "DELETE" {
			r.ServeHTTP(w, q)
			return
		}
		_, _ = io.WriteString(w, `{"action":{"id":1,"command":"delete_server","status":"error","progress":50,"started":"2016-01-30T23:55:00Z","finished":"2016-01-30T23:55:00Z","resources":[],"error":{"code":"action_failed","message":"Action failed"}}}`)
	})
	c, _ := hetznerTrial(func(*testing.T) replica { return r }).open(t, key{"token": hetznerGood}, func(http.Handler) http.Handler { return front })
	if err := c.remove(t.Context(), id); hetznerCode(err) != "company_refused" || !strings.Contains(err.Error(), "Action failed") {
		t.Errorf("%v", err)
	}
}
