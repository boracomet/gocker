package rent

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/boracomet/gocker/internal/core"
)

const upcloudToken = "ucat_01DQE3AJDEBFEKECFM558TGH2F"

// upcloudCopy answers as https://developers.upcloud.com/1.3/ and the OpenAPI description there say.
type upcloudCopy struct {
	mu       sync.Mutex // a question whose answer got lost may still be at work when the next one comes
	t        *testing.T
	servers  []*upcloudServer
	disks    []*upcloudDisk
	n        int
	refuse   [2]string // the status and code with which it refuses the next servers
	halfway  bool      // and then leaves the disk behind
	currency bool      // the price list names its currency, as the OpenAPI description says and the guide does not
	log      []string
}

type upcloudServer struct {
	uuid, state, next string
	wait              int // so many looks until next becomes the state
	in                map[string]any
	disk              *upcloudDisk
}

type upcloudDisk struct {
	uuid, kind, origin, server string // kind: normal or backup
	labels                     []any
	plan                       bool // it is included in the plan of its server
	going                      int  // deleting it takes so many looks
}

func (c *upcloudCopy) orders(r *http.Request) bool {
	return r.Method == http.MethodPost && r.URL.Path == "/1.3/server"
}

func (c *upcloudCopy) costs() (out []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, s := range c.servers {
		out = append(out, "server "+s.uuid)
	}
	for _, d := range c.disks {
		out = append(out, d.kind+" "+d.uuid)
	}
	return out
}

func (c *upcloudCopy) got(t *testing.T, w wish) {
	t.Helper()
	if len(c.servers) != 1 {
		t.Fatalf("%d servers", len(c.servers))
	}
	in := c.servers[0].in
	raw, _ := json.Marshal([]any{in["hostname"], in["zone"], in["plan"], in["user_data"], in["login_user"], in["labels"], in["metadata"], in["firewall"], in["simple_backup"]})
	label := []any{map[string]any{"key": "gocker", "value": w.Mark}}
	want, _ := json.Marshal([]any{w.Name, w.Place, w.Size, w.Script,
		map[string]any{"username": "root", "create_password": "no", "ssh_keys": map[string]any{"ssh_key": []any{w.Key}}},
		map[string]any{"label": label}, "yes", "off", "no"})
	if string(raw) != string(want) {
		t.Errorf("got  %s\nwant %s", raw, want)
	}
	if got, _ := json.Marshal(c.servers[0].disk.labels); !strings.Contains(string(got), w.Mark) {
		t.Errorf("the disk does not carry the mark: %s", got)
	}
}

func (c *upcloudCopy) no(w http.ResponseWriter, status int, code, said string) {
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"error_code": code, "error_message": said}})
}

func (c *upcloudCopy) id(prefix string) string {
	c.n++
	return fmt.Sprintf("%s000000-0000-4000-8000-%012d", prefix, c.n)
}

var upcloudUUID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

const upcloudPlans = `{"plans":{"plan":[
 {"core_number":1,"memory_amount":2048,"name":"1xCPU-2GB","public_traffic_out":2048,"storage_size":50,"storage_tier":"maxiops","family":"general_purpose","current_offering":"no"},
 {"core_number":1,"memory_amount":1024,"name":"STARTER-1xCPU-1GB","public_traffic_out":512,"storage_size":10,"storage_tier":"standard","family":"starter","current_offering":"yes"},
 {"core_number":2,"memory_amount":4096,"name":"PREMIUM-2xCPU-4GB","public_traffic_out":3072,"storage_size":50,"storage_tier":"maxiops","family":"premium","current_offering":"yes"},
 {"core_number":1,"memory_amount":4096,"name":"CLOUDNATIVE-1xCPU-4GB","public_traffic_out":1024,"storage_size":0,"storage_tier":null,"family":"cloud_native","current_offering":"yes"},
 {"core_number":32,"memory_amount":393216,"name":"GPU-32xCPU-384GB-2xL40S","public_traffic_out":44,"gpu_amount":2,"storage_size":0,"storage_tier":null,"gpu_model":"NVIDIA L40S","family":"gpu","current_offering":"yes"}]}}`

const upcloudZones = `{"zones":{"zone":[
 {"description":"Frankfurt #1","id":"de-fra1","public":"yes"},
 {"description":"Fake private cloud","id":"fi-fake-priv-cloud","parent_zone":"fi-hel1","public":"no"},
 {"description":"London #1","id":"uk-lon1","public":"yes"}]}}`

const upcloudPrices = `"zone":[
 {"name":"de-fra1","firewall":{"amount":1,"price":0.5},"ipv4_address":{"amount":1,"price":0.3},"server_core":{"amount":1,"price":1.3},"storage_maxiops":{"amount":1,"price":0.028},
  "server_plan_1xCPU-2GB":{"amount":1,"price":2.2321},"server_plan_STARTER-1xCPU-1GB":{"amount":1,"price":0.4464},"server_plan_PREMIUM-2xCPU-4GB":{"amount":1,"price":4.4642},"server_plan_CLOUDNATIVE-1xCPU-4GB":{"amount":1,"price":0.2}},
 {"name":"fi-fake-priv-cloud","server_plan_STARTER-1xCPU-1GB":{"amount":1,"price":0.1}},
 {"name":"uk-lon1","server_plan_PREMIUM-2xCPU-4GB":{"amount":1,"price":5}}]`

func (c *upcloudCopy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.log = append(c.log, r.Method+" "+r.URL.RequestURI())
	w.Header().Set("Content-Type", "application/json; charset=UTF-8")
	if r.Header.Get("Authorization") != "Bearer "+upcloudToken {
		c.no(w, 401, "AUTHENTICATION_FAILED", "Authentication failed using the given username and password.")
		return
	}
	path, ok := strings.CutPrefix(r.URL.Path, "/1.3/")
	if !ok {
		c.no(w, 404, "API_VERSION_INVALID", "The API version is invalid.")
		return
	}
	at := strings.Split(path, "/")
	q := r.URL.Query()
	switch route := r.Method + " " + at[0]; {
	case r.Method+" "+path == "GET account":
		io.WriteString(w, `{"account":{"credits":9972.2324,"username":"my_sub_account","resource_limits":{"cores":200}}}`)
	case r.Method+" "+path == "GET account/details/my_sub_account":
		io.WriteString(w, `{"account":{"main_account":"mymain","type":"sub","username":"my_sub_account","currency":"EUR"}}`)
	case r.Method+" "+path == "GET plan":
		io.WriteString(w, upcloudPlans)
	case r.Method+" "+path == "GET zone":
		io.WriteString(w, upcloudZones)
	case r.Method+" "+path == "GET price":
		if c.currency {
			io.WriteString(w, `{"prices":{"currency":"USD",`+upcloudPrices+`}}`)
			return
		}
		io.WriteString(w, `{"prices":{`+upcloudPrices+`}}`)
	case r.Method+" "+path == "GET storage/template":
		c.page(w, q, 100, "storages", "storage", c.templates())
	case r.Method+" "+path == "GET storage/private":
		var all []map[string]any
		c.disks = slices.DeleteFunc(c.disks, func(d *upcloudDisk) bool { d.going--; return d.going == 0 })
		for _, d := range c.disks {
			state := "online"
			if d.going > 0 {
				state = "pending_delete"
			}
			if match(q, d.labels) {
				all = append(all, map[string]any{"access": "private", "encrypted": "no", "labels": d.labels, "license": 0, "size": 10, "state": state, "title": "disk", "type": d.kind, "uuid": d.uuid})
			}
		}
		c.page(w, q, 100, "storages", "storage", all)
	case route == "DELETE storage" && len(at) == 2:
		c.deleteDisk(w, at[1], q.Get("backups"))
	case r.Method+" "+path == "GET server":
		var all []map[string]any
		for _, s := range c.servers {
			if match(q, labelsOf(s.in)) {
				v := c.view(s)
				delete(v, "ip_addresses") // the list holds only the most relevant
				delete(v, "storage_devices")
				all = append(all, v)
			}
		}
		c.page(w, q, 1000, "servers", "server", all)
	case r.Method+" "+path == "POST server":
		c.create(w, r)
	case at[0] == "server" && len(at) > 1:
		c.server(w, r, at[1], strings.Join(at[2:], "/"))
	default:
		c.t.Errorf("the documentation knows no %s %s", r.Method, r.URL.Path)
		c.no(w, 404, "NOT_FOUND", "There is no such operation.")
	}
}

// match filters as "?label=key=value" does: keys in any case, values exactly.
func match(q url.Values, labels []any) bool {
	for _, want := range q["label"] {
		key, value, _ := strings.Cut(want, "=")
		if !slices.ContainsFunc(labels, func(l any) bool {
			m := l.(map[string]any)
			return strings.EqualFold(m["key"].(string), key) && m["value"] == value
		}) {
			return false
		}
	}
	return true
}

func labelsOf(in map[string]any) []any {
	l, _ := in["labels"].(map[string]any)
	out, _ := l["label"].([]any)
	return out
}

func (c *upcloudCopy) page(w http.ResponseWriter, q url.Values, most int, outer, inner string, all []map[string]any) {
	limit, offset := 25, 0
	if s := q.Get("limit"); s != "" {
		limit, _ = strconv.Atoi(s)
	}
	if s := q.Get("offset"); s != "" {
		offset, _ = strconv.Atoi(s)
	}
	if limit < 1 || limit > most || offset < 0 {
		c.no(w, 400, "REQUEST_INVALID", "Invalid limit or offset.")
		return
	}
	part := all[min(offset, len(all)):min(offset+limit, len(all))]
	if part == nil {
		part = []map[string]any{}
	}
	_ = json.NewEncoder(w).Encode(map[string]any{outer: map[string]any{inner: part}})
}

const upcloudNoble = "01000000-0000-4000-8000-000030240200"

func (c *upcloudCopy) templates() (out []map[string]any) {
	add := func(title, kind, access, uuid string) {
		out = append(out, map[string]any{"access": access, "encrypted": "no", "labels": []any{}, "license": 0, "size": 5, "state": "online", "template_type": kind, "title": title, "type": "template", "uuid": uuid})
	}
	for i := range 110 {
		add(fmt.Sprintf("AlmaLinux %d", i), "cloud-init", "public", fmt.Sprintf("01000000-0000-4000-8000-00004000%04d", i))
	}
	add("Windows Server 2025 Standard", "native", "public", "01000000-0000-4000-8000-000010090100")
	add("Ubuntu Server 22.04 LTS (Jammy Jellyfish)", "cloud-init", "public", "01000000-0000-4000-8000-000030220200")
	add("Ubuntu Server 24.04 LTS (Noble Numbat)", "cloud-init", "public", upcloudNoble)
	add("Ubuntu Server 24.04 LTS (with NVIDIA drivers & CUDA)", "cloud-init", "public", "01000000-0000-4000-8000-000030240300")
	add("Ubuntu Server 26.04 LTS", "native", "public", "01000000-0000-4000-8000-000030260100")
	add("Ubuntu Server 26.04 LTS", "cloud-init", "private", "01f3286c-a5ea-4670-8121-d0b9767d625b")
	add("Debian GNU/Linux 12 (Bookworm)", "cloud-init", "public", "01000000-0000-4000-8000-000020070100")
	return out
}

func (c *upcloudCopy) create(w http.ResponseWriter, r *http.Request) {
	var body map[string]map[string]any
	if r.Header.Get("Content-Type") != "application/json" || json.NewDecoder(r.Body).Decode(&body) != nil || body["server"] == nil {
		c.no(w, 400, "REQUEST_INVALID", "Invalid request parameters or malformed request body")
		return
	}
	in := body["server"]
	for k := range in {
		if !slices.Contains([]string{"zone", "title", "hostname", "plan", "labels", "metadata", "user_data", "login_user", "firewall", "simple_backup", "networking", "storage_devices"}, k) {
			c.no(w, 400, "REQUEST_INVALID", "Unknown attribute "+k)
			return
		}
	}
	for k, code := range map[string]string{"zone": "ZONE_MISSING", "title": "SERVER_TITLE_MISSING", "hostname": "HOSTNAME_MISSING", "storage_devices": "STORAGE_DEVICES_MISSING"} {
		if in[k] == nil || in[k] == "" {
			c.no(w, 400, code, "The required attribute "+k+" is missing from the request.")
			return
		}
	}
	if !strings.Contains(upcloudZones, `"id":"`+in["zone"].(string)+`"`) {
		c.no(w, 400, "ZONE_INVALID", "The attribute zone has an invalid value.")
		return
	}
	list, _ := in["storage_devices"].(map[string]any)["storage_device"].([]any)
	if len(list) != 1 {
		c.no(w, 400, "STORAGE_DEVICE_MISSING", "The storage_device block is missing from the request.")
		return
	}
	disk := list[0].(map[string]any)
	if disk["action"] != "clone" || disk["title"] == "" || disk["title"] == nil {
		c.no(w, 400, "STORAGE_TITLE_MISSING", "The required attribute title is missing from the storage_device block.")
		return
	}
	if disk["storage"] != upcloudNoble {
		c.no(w, 400, "STORAGE_INVALID", "The attribute storage has an invalid value.")
		return
	}
	if disk["size"] != 10.0 || disk["tier"] != "standard" { // what the plan holds; the rest would cost extra
		c.t.Errorf("the disk is not the one of the plan: %v", disk)
	}
	if in["metadata"] != "yes" {
		c.no(w, 409, "METADATA_DISABLED_ON_CLOUD-INIT", "Metadata must be enabled when a cloud-init template is cloned.")
		return
	}
	var nets []string
	for _, x := range in["networking"].(map[string]any)["interfaces"].(map[string]any)["interface"].([]any) {
		n := x.(map[string]any)
		for _, a := range n["ip_addresses"].(map[string]any)["ip_address"].([]any) {
			nets = append(nets, n["type"].(string)+" "+a.(map[string]any)["family"].(string))
		}
	}
	if !slices.Equal(nets, []string{"public IPv4", "utility IPv4"}) {
		c.t.Errorf("networks: %v", nets)
	}
	labels, _ := disk["labels"].([]any)
	if c.refuse[0] != "" {
		status, _ := strconv.Atoi(c.refuse[0])
		if c.halfway {
			c.disks = append(c.disks, &upcloudDisk{uuid: c.id("01"), kind: "normal", labels: labels})
		}
		c.no(w, status, c.refuse[1], "The words of the company.")
		return
	}
	s := &upcloudServer{uuid: c.id("00"), state: "maintenance", next: "started", wait: 2, in: in}
	s.disk = &upcloudDisk{uuid: c.id("01"), kind: "normal", server: s.uuid, labels: labels, plan: true}
	c.servers, c.disks = append(c.servers, s), append(c.disks, s.disk)
	if in["simple_backup"] != "no" { // the default of the account
		c.backup(s.disk)
	}
	w.WriteHeader(202)
	_ = json.NewEncoder(w).Encode(map[string]any{"server": c.view(s)})
}

func (c *upcloudCopy) backup(d *upcloudDisk) {
	c.disks = append(c.disks, &upcloudDisk{uuid: c.id("01"), kind: "backup", origin: d.uuid, labels: d.labels})
}

func (c *upcloudCopy) view(s *upcloudServer) map[string]any {
	devices := []any{}
	for i, d := range c.disks {
		if d.server != s.uuid {
			continue
		}
		v := map[string]any{"address": fmt.Sprintf("virtio:%d", i), "boot_disk": "0", "labels": d.labels, "storage": d.uuid, "storage_encrypted": "no", "storage_size": 10, "storage_title": "disk", "type": "disk"}
		if d.labels == nil {
			v["labels"] = []any{}
		}
		if d.plan {
			v["part_of_plan"] = "yes"
		}
		devices = append(devices, v)
	}
	return map[string]any{
		"storage_devices": map[string]any{"storage_device": devices},
		"uuid":            s.uuid, "state": s.state, "title": s.in["title"], "hostname": s.in["hostname"], "zone": s.in["zone"], "plan": s.in["plan"],
		"core_number": "1", "memory_amount": "1024", "license": 0, "labels": s.in["labels"],
		"ip_addresses": map[string]any{"ip_address": []any{
			map[string]any{"access": "utility", "address": "10.0.0.7", "family": "IPv4"},
			map[string]any{"access": "public", "address": "2a04:3540:1000:811::1", "family": "IPv6"},
			map[string]any{"access": "public", "address": "94.237.0.207", "family": "IPv4"},
		}},
	}
}

func (c *upcloudCopy) server(w http.ResponseWriter, r *http.Request, uuid, rest string) {
	if !upcloudUUID.MatchString(uuid) {
		c.no(w, 400, "SERVER_INVALID", "The server UUID has an invalid value.")
		return
	}
	i := slices.IndexFunc(c.servers, func(s *upcloudServer) bool { return s.uuid == uuid })
	if i < 0 {
		c.no(w, 404, "SERVER_NOT_FOUND", "The server "+uuid+" does not exist.")
		return
	}
	s := c.servers[i]
	if s.next != "" {
		if s.wait--; s.wait < 0 {
			s.state, s.next = s.next, ""
		}
	}
	switch r.Method + " " + rest {
	case "GET ":
		_ = json.NewEncoder(w).Encode(map[string]any{"server": c.view(s)})
	case "POST stop":
		var in struct {
			Stop struct {
				Type string `json:"stop_type"`
			} `json:"stop_server"`
		}
		if json.NewDecoder(r.Body).Decode(&in) != nil || in.Stop.Type != "hard" {
			c.t.Errorf("a soft stop may never end")
		}
		if s.state != "started" || s.next != "" {
			c.no(w, 409, "SERVER_STATE_ILLEGAL", "The server is in a state in which it cannot be used.")
			return
		}
		s.next, s.wait = "stopped", 2
		_ = json.NewEncoder(w).Encode(map[string]any{"server": c.view(s)})
	case "DELETE ":
		if s.state != "stopped" {
			c.no(w, 409, "SERVER_STATE_ILLEGAL", "The server is in a state in which it cannot be used.")
			return
		}
		c.servers = slices.Delete(c.servers, i, i+1)
		on := r.URL.Query().Get("storages")
		for _, d := range c.disks { // all of them, whoever made them
			if d.server == s.uuid {
				d.server = ""
				if on == "1" || on == "true" {
					c.drop(d, r.URL.Query().Get("backups"))
				}
			}
		}
		w.WriteHeader(204)
	case "POST storage/detach":
		var in struct {
			Device struct{ Address string } `json:"storage_device"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		for i, d := range c.disks {
			if d.server == s.uuid && in.Device.Address == fmt.Sprintf("virtio:%d", i) {
				d.server = ""
				_ = json.NewEncoder(w).Encode(map[string]any{"server": c.view(s)})
				return
			}
		}
		c.no(w, 409, "DEVICE_ADDRESS_NOT_IN_USE", "There was no storage device attached to the specified device address.")
	default:
		c.t.Errorf("the documentation knows no %s %s", r.Method, r.URL.Path)
		c.no(w, 404, "NOT_FOUND", "There is no such operation.")
	}
}

func (c *upcloudCopy) deleteDisk(w http.ResponseWriter, uuid, backups string) {
	i := slices.IndexFunc(c.disks, func(d *upcloudDisk) bool { return d.uuid == uuid })
	switch {
	case i < 0:
		c.no(w, 404, "STORAGE_NOT_FOUND", "The storage does not exist.")
	case c.disks[i].server != "":
		c.no(w, 409, "STORAGE_ATTACHED", "The storage is currently attached to a server.")
	case c.disks[i].going > 0:
		c.no(w, 409, "STORAGE_STATE_ILLEGAL", "The storage is in a state in which it cannot be used.")
	default:
		c.drop(c.disks[i], backups)
		w.WriteHeader(204)
	}
}

// drop schedules a disk for deletion. Its backups stay unless somebody asks for the opposite.
func (c *upcloudCopy) drop(d *upcloudDisk, backups string) {
	for _, x := range c.disks {
		if x == d || backups == "delete" && x.origin == d.uuid {
			x.going = 3
		}
	}
}

func upcloudTrial(change func(*upcloudCopy)) trial {
	return trial{
		kind: upcloudKind, good: key{"token": upcloudToken}, wrong: key{"token": "ucat_01WRONGWRONGWRONGWRONGWRON"},
		serve: func(t *testing.T) replica {
			c := &upcloudCopy{t: t}
			if change != nil {
				change(c)
			}
			return c
		},
	}
}

func TestUpCloud(t *testing.T) { upcloudTrial(nil).run(t) }

func TestUpCloudOffers(t *testing.T) {
	for _, named := range []bool{false, true} {
		x := upcloudTrial(func(c *upcloudCopy) { c.currency = named })
		c, _ := x.open(t, x.good, nil)
		o, err := c.offers(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		o.tidy()
		got, _ := json.Marshal(o)
		want := `{"currency":"EUR","places":[{"id":"de-fra1","name":"Frankfurt #1","country":"DE"},{"id":"uk-lon1","name":"London #1","country":"GB"}],` +
			`"sizes":[{"id":"STARTER-1xCPU-1GB","name":"STARTER-1xCPU-1GB","cores":1,"memory":1073741824,"disk":10737418240,"arch":"amd64","own":false,"prices":{"de-fra1":{"month":"3.00","hour":"0.004464"}}},` +
			`{"id":"PREMIUM-2xCPU-4GB","name":"PREMIUM-2xCPU-4GB","cores":2,"memory":4294967296,"disk":53687091200,"arch":"amd64","own":false,"prices":{"de-fra1":{"month":"30.00","hour":"0.044642"},"uk-lon1":{"month":"33.60","hour":"0.050000"}}}],` +
			`"systems":[{"id":"ubuntu-24.04","name":"Ubuntu 24.04"},{"id":"ubuntu-22.04","name":"Ubuntu 22.04"},{"id":"debian-12","name":"Debian 12"}]}`
		if named {
			want = strings.Replace(want, "EUR", "USD", 1)
		}
		if string(got) != want {
			t.Errorf("got  %s\nwant %s", got, want)
		}
	}
}

func TestUpCloudFindsOnEveryPage(t *testing.T) {
	x := upcloudTrial(nil)
	c, r := x.open(t, x.good, nil)
	if _, err := c.create(t.Context(), x.wish(t, c)); err != nil {
		t.Fatal(err)
	}
	u := r.(*upcloudCopy)
	for range 129 {
		u.servers = append(u.servers, &upcloudServer{uuid: u.id("00"), state: "started", in: map[string]any{"labels": u.servers[0].in["labels"]}})
	}
	all, err := c.find(t.Context(), ordered.Mark)
	if err != nil || len(all) != 130 {
		t.Errorf("%d of 130 %v", len(all), err)
	}
	u.servers[0].in["labels"] = map[string]any{"label": []any{}}
	if all, err := c.find(t.Context(), ordered.Mark); err != nil || len(all) != 129 {
		t.Errorf("%d of 129 %v", len(all), err)
	}
}

// Some lists may not know pages at all and answer with everything each time.
func TestUpCloudListWithoutPages(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, `{"storages":{"storage":[{"uuid":"a","labels":[{"key":"gocker","value":"m"}]},{"uuid":"b","labels":[]}]}}`)
	}))
	defer s.Close()
	c, _ := upcloudKind.open(key{"token": "x"}, s.URL, client())
	all, err := c.(*upcloud).list(t.Context(), "/storage/private", "m")
	if err != nil || len(all) != 1 || all[0].UUID != "a" {
		t.Errorf("%+v %v", all, err)
	}
}

func TestUpCloudRefuses(t *testing.T) {
	for _, x := range []struct{ status, code, want string }{
		{"409", "SERVER_RESOURCES_UNAVAILABLE", "sold_out"},
		{"409", "STORAGE_RESOURCES_UNAVAILABLE", "sold_out"},
		{"403", "SERVER_CORE_LIMIT_REACHED", "account_limit"},
		{"403", "SERVER_IP_LIMIT_REACHED", "account_limit"},
		{"409", "SERVER_CREATING_LIMIT_REACHED", "company_refused"},
		{"402", "INSUFFICIENT_CREDITS", "account_payment"},
		{"403", "TRIAL_PERIOD_OVER", "account_payment"},
		{"403", "SERVER_FORBIDDEN", "key_rights"},
		{"403", "PLAN_CORE_NUMBER_ILLEGAL", "company_refused"},
		{"400", "HOSTNAME_INVALID", "company_refused"},
	} {
		for _, halfway := range []bool{false, true} {
			y := upcloudTrial(func(c *upcloudCopy) { c.refuse, c.halfway = [2]string{x.status, x.code}, halfway })
			c, r := y.open(t, y.good, nil)
			_, err := c.create(t.Context(), y.wish(t, c))
			var told *core.Error
			if !errors.As(err, &told) || told.Code != x.want {
				t.Errorf("%s: want %s, got %v", x.code, x.want, err)
			}
			if x.want == "account_payment" && !strings.Contains(told.Message.EN, "balance") {
				t.Errorf("%s: %s", x.code, told.Message.EN) // a way to pay alone does not help there
			}
			if x.want == "company_refused" && !strings.Contains(told.Message.EN, "The words of the company.") {
				t.Errorf("%s: %s", x.code, told.Message.EN)
			}
			if left := r.costs(); len(left) > 0 {
				t.Errorf("%s left %v", x.code, left)
			}
		}
	}
}

// The OpenAPI description names the fields of an error differently than the guide.
func TestUpCloudWords(t *testing.T) {
	for _, body := range []string{`{"error":{"error_code":"A","error_message":"b"}}`, `{"error":{"code":"A","message":"b"}}`} {
		if code, said := upcloudWords(400, []byte(body)); code != "A" || said != "b" {
			t.Errorf("%s: %q %q", body, code, said)
		}
	}
}

func TestUpCloudRemovesOnlyItsOwn(t *testing.T) {
	x := upcloudTrial(nil)
	c, r := x.open(t, x.good, nil)
	u := r.(*upcloudCopy)
	m, err := c.create(t.Context(), x.wish(t, c))
	if err != nil {
		t.Fatal(err)
	}
	u.backup(u.servers[0].disk) // somebody made one there by hand
	u.disks = append(u.disks, &upcloudDisk{uuid: u.id("01"), kind: "normal"})
	theirs := []string{"backup " + u.disks[1].uuid, "normal " + u.disks[2].uuid}
	// It is still being made: remove has to wait, stop it, wait again and only then delete it.
	if err := c.remove(t.Context(), m.ID); err != nil {
		t.Fatal(err)
	}
	if left := r.costs(); !slices.Equal(left, theirs) {
		t.Errorf("left %v, want only what is not ours, %v", left, theirs)
	}
}

// Somebody deleted the server there and kept its disk.
func TestUpCloudRemovesTheDiskAlone(t *testing.T) {
	x := upcloudTrial(nil)
	c, r := x.open(t, x.good, nil)
	u := r.(*upcloudCopy)
	m, err := c.create(t.Context(), x.wish(t, c))
	if err != nil {
		t.Fatal(err)
	}
	u.backup(u.servers[0].disk)
	theirs := []string{"backup " + u.disks[1].uuid}
	u.servers[0].disk.server = ""
	u.servers = nil
	if _, err := c.look(t.Context(), m.ID); !errors.Is(err, errGone) {
		t.Errorf("look: %v", err)
	}
	if err := c.remove(t.Context(), m.ID); err != nil {
		t.Fatal(err)
	}
	if left := r.costs(); !slices.Equal(left, theirs) {
		t.Errorf("left %v, want %v", left, theirs)
	}
}

// UpCloud deletes every disk of a server together with it. One that somebody attached there has to come off first.
func TestUpCloudKeepsDisksOfOthers(t *testing.T) {
	x := upcloudTrial(nil)
	c, r := x.open(t, x.good, nil)
	u := r.(*upcloudCopy)
	m, err := c.create(t.Context(), x.wish(t, c))
	if err != nil {
		t.Fatal(err)
	}
	var others []string
	for range 2 {
		d := &upcloudDisk{uuid: u.id("01"), kind: "normal", server: u.servers[0].uuid}
		u.disks, others = append(u.disks, d), append(others, "normal "+d.uuid)
	}
	if err := c.remove(t.Context(), m.ID); err != nil {
		t.Fatal(err)
	}
	if left := r.costs(); !slices.Equal(left, others) {
		t.Errorf("left %v, want %v", left, others)
	}
}

// Setting a server up again there gives it a new disk without the mark, and may leave the old one beside it.
func TestUpCloudRemovesARebuiltServer(t *testing.T) {
	x := upcloudTrial(nil)
	c, r := x.open(t, x.good, nil)
	u := r.(*upcloudCopy)
	m, err := c.create(t.Context(), x.wish(t, c))
	if err != nil {
		t.Fatal(err)
	}
	u.disks[0].server = ""
	u.disks = append(u.disks, &upcloudDisk{uuid: u.id("01"), kind: "normal", server: u.servers[0].uuid, plan: true})
	if err := c.remove(t.Context(), m.ID); err != nil {
		t.Fatal(err)
	}
	if left := r.costs(); len(left) > 0 {
		t.Errorf("still costs money: %v", left)
	}
}

// Only UpCloud's own word means that a server is gone, not the 404 of something in between.
func TestUpCloudStrange404(t *testing.T) {
	x := upcloudTrial(nil)
	strange := false
	c, r := x.open(t, x.good, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
			if strange && strings.HasPrefix(q.URL.Path, "/1.3/server/") {
				http.NotFound(w, q)
				return
			}
			next.ServeHTTP(w, q)
		})
	})
	m, err := c.create(t.Context(), x.wish(t, c))
	if err != nil {
		t.Fatal(err)
	}
	strange = true
	if _, err := c.look(t.Context(), m.ID); err == nil || errors.Is(err, errGone) {
		t.Errorf("look: %v", err)
	}
	if err := c.remove(t.Context(), m.ID); err == nil {
		t.Errorf("remove says that it is gone, but there is %v", r.costs())
	}
}

func TestUpCloudCreateIsSentOnce(t *testing.T) {
	x := upcloudTrial(func(c *upcloudCopy) { c.refuse = [2]string{"503", ""} })
	c, r := x.open(t, x.good, nil)
	if _, err := c.create(t.Context(), x.wish(t, c)); err == nil {
		t.Fatal("no error")
	}
	n := 0
	for _, l := range r.(*upcloudCopy).log {
		if strings.HasPrefix(l, "POST ") {
			n++
		}
		if strings.HasPrefix(l, "DELETE ") {
			t.Errorf("deletes although nobody knows what happened: %s", l)
		}
	}
	if n != 1 {
		t.Errorf("sent %d times", n)
	}
}
