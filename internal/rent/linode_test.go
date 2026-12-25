package rent

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/boracomet/gocker/internal/core"
)

const (
	linodeGood = "f0c1a2b3c4d5e6f708192a3b4c5d6e7f8091a2b3c4d5e6f708192a3b4c5d6e7f"
	linodeRead = "00c1a2b3c4d5e6f708192a3b4c5d6e7f8091a2b3c4d5e6f708192a3b4c5d6e00"
)

// linodeCopy answers as https://techdocs.akamai.com/linode-api/reference describes it. Regions, types, availability and
// images are cut out of what https://api.linode.com/v4 itself answers without a key.
type linodeCopy struct {
	t          *testing.T
	mu         sync.Mutex
	next       int
	setting    string // interfaces_for_new_linodes of the account
	backups    bool   // backups_enabled of the account
	servers    []map[string]any
	sent       []map[string]any // what was sent to make each server
	volumes    []map[string]any
	ips        []map[string]any
	snapshots  map[string]any  // current and in_progress
	soldOut    map[string]bool // "region size"
	refuse     map[string]string
	restricted bool // the user behind the key may not see servers
	busy       int  // so many times the server cannot be deleted yet
	page       int  // the most entries of a page, less than the real one so that there are several
}

func newLinodeCopy(t *testing.T) *linodeCopy {
	return &linodeCopy{t: t, next: 100, setting: "linode_default_but_legacy_config_allowed", soldOut: map[string]bool{}, refuse: map[string]string{}, page: 2}
}

const linodeRegions = `[
 {"id":"us-east","label":"Newark, NJ","country":"us","capabilities":["Linodes","Backups","Cloud Firewall","Metadata","Linode Interfaces"],"status":"ok","site_type":"core"},
 {"id":"de-fra-2","label":"Frankfurt 2, DE","country":"de","capabilities":["Linodes","Metadata","Premium Plans","Linode Interfaces"],"status":"ok","site_type":"core"},
 {"id":"br-gru","label":"Sao Paulo, BR","country":"br","capabilities":["Linodes","Metadata","Linode Interfaces"],"status":"ok","site_type":"core"},
 {"id":"xx-old","label":"Nowhere, US","country":"us","capabilities":["Linodes"],"status":"ok","site_type":"core"},
 {"id":"xx-out","label":"Outage, US","country":"us","capabilities":["Linodes","Metadata"],"status":"outage","site_type":"core"},
 {"id":"us-den-1","label":"Denver, CO","country":"us","capabilities":["Linodes","Metadata"],"status":"ok","site_type":"distributed"}]`

const linodeTypes = `[
 {"id":"g6-nanode-1","label":"Nanode 1GB","price":{"hourly":0.0075,"monthly":5.0},"region_prices":[{"id":"id-cgk","hourly":0.009,"monthly":6.0},{"id":"br-gru","hourly":0.0105,"monthly":7.0}],"addons":{"backups":{"price":{"hourly":0.003,"monthly":2.0},"region_prices":[]}},"memory":1024,"disk":25600,"transfer":1000,"vcpus":1,"gpus":0,"network_out":1000,"class":"nanode","successor":null,"capabilities":[],"accelerated_devices":0},
 {"id":"g6-standard-1","label":"Linode 2GB","price":{"hourly":0.018,"monthly":12.0},"region_prices":[],"memory":2048,"disk":51200,"transfer":2000,"vcpus":1,"gpus":0,"network_out":2000,"class":"standard","successor":null,"capabilities":[],"accelerated_devices":0},
 {"id":"g5-standard-1","label":"Linode 2GB","price":{"hourly":0.015,"monthly":10.0},"region_prices":[],"memory":2048,"disk":30720,"transfer":2000,"vcpus":1,"gpus":0,"network_out":1000,"class":"standard","successor":"g6-standard-1","capabilities":[],"accelerated_devices":0},
 {"id":"g8-dedicated-4-2","label":"G8 Dedicated 4x2","price":{"hourly":0.07,"monthly":null},"region_prices":[{"id":"id-cgk","hourly":0.084,"monthly":null},{"id":"br-gru","hourly":0.098,"monthly":null}],"memory":4096,"disk":41984,"transfer":0,"vcpus":2,"gpus":0,"network_out":4000,"class":"dedicated","successor":null,"capabilities":[],"accelerated_devices":0},
 {"id":"g2-gpu-rtx4000a1-s","label":"RTX4000 Ada x1 Small","price":{"hourly":0.52,"monthly":null},"region_prices":[],"memory":16384,"disk":524288,"transfer":0,"vcpus":4,"gpus":1,"network_out":10000,"class":"gpu","successor":null,"capabilities":[],"accelerated_devices":0},
 {"id":"g1-accelerated-netint-vpu-t1u1-s","label":"NETINT Quadra T1U x1 Small","price":{"hourly":0.42,"monthly":280.0},"region_prices":[],"memory":16384,"disk":204800,"transfer":0,"vcpus":8,"gpus":0,"network_out":10000,"class":"accelerated","successor":null,"capabilities":[],"accelerated_devices":1}]`

const linodeImages = `[
 {"id":"linode/debian12","label":"Debian 12","deprecated":false,"is_public":true,"vendor":"Debian","status":"available","capabilities":["cloud-init","distributed-sites"]},
 {"id":"linode/debian13","label":"Debian 13","deprecated":false,"is_public":true,"vendor":"Debian","status":"available","capabilities":["cloud-init"]},
 {"id":"linode/debian13-kube-v1.34.12","label":"Kubernetes 1.34.12 on Debian 13","deprecated":false,"is_public":true,"vendor":"Debian","status":"available","capabilities":["cloud-init"]},
 {"id":"linode/ubuntu22.04-kube","label":"Ubuntu 22.04 LTS KPP","deprecated":false,"is_public":true,"vendor":"Ubuntu","status":"available","capabilities":["cloud-init"]},
 {"id":"linode/ubuntu24.04","label":"Ubuntu 24.04 LTS","deprecated":false,"is_public":true,"vendor":"Ubuntu","status":"available","capabilities":["cloud-init","distributed-sites"]},
 {"id":"linode/ubuntu26.04","label":"Ubuntu 26.04 LTS","deprecated":false,"is_public":true,"vendor":"Ubuntu","status":"available","capabilities":["cloud-init","distributed-sites"]},
 {"id":"linode/ubuntu26.10","label":"Ubuntu 26.10","deprecated":false,"is_public":true,"vendor":"Ubuntu","status":"available","capabilities":["cloud-init"]},
 {"id":"linode/ubuntu22.04","label":"Ubuntu 22.04 LTS","deprecated":false,"is_public":true,"vendor":"Ubuntu","status":"available","capabilities":[]},
 {"id":"linode/ubuntu20.04","label":"Ubuntu 20.04 LTS","deprecated":true,"is_public":true,"vendor":"Ubuntu","status":"available","capabilities":["cloud-init"]},
 {"id":"linode/debian11","label":"Debian 11","deprecated":true,"is_public":true,"vendor":"Debian","status":"available","capabilities":["cloud-init"]},
 {"id":"linode/alpine3.23","label":"Alpine 3.23","deprecated":false,"is_public":true,"vendor":"Alpine","status":"available","capabilities":["cloud-init"]}]`

func linodeEntries(raw string) (out []map[string]any) {
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		panic(err)
	}
	return out
}

func (c *linodeCopy) availability(region string) (out []map[string]any) {
	for _, r := range linodeEntries(linodeRegions) {
		for _, t := range linodeEntries(linodeTypes) {
			at, plan := r["id"].(string), t["id"].(string)
			if region == "" || region == at {
				out = append(out, map[string]any{"region": at, "plan": plan, "available": !c.soldOut[at+" "+plan]})
			}
		}
	}
	return out
}

func (c *linodeCopy) orders(r *http.Request) bool {
	return r.Method == "POST" && r.URL.Path == "/linode/instances"
}

func (c *linodeCopy) costs() (out []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, s := range c.servers {
		out = append(out, fmt.Sprint("server ", s["id"]))
	}
	for _, v := range c.volumes {
		out = append(out, fmt.Sprint("volume ", v["id"]))
	}
	for _, i := range c.ips {
		out = append(out, fmt.Sprint("address ", i["address"]))
	}
	return out
}

func (c *linodeCopy) got(t *testing.T, w wish) {
	c.mu.Lock()
	defer c.mu.Unlock()
	in := c.sent[len(c.sent)-1]
	script, _ := base64.StdEncoding.DecodeString(in["metadata"].(map[string]any)["user_data"].(string))
	if string(script) != w.Script {
		t.Errorf("script %q", script)
	}
	if keys := in["authorized_keys"].([]any); len(keys) != 1 || keys[0] != w.Key {
		t.Errorf("key %v", keys)
	}
	if in["region"] != w.Place || in["type"] != w.Size || in["image"] != "linode/ubuntu26.04" || in["label"] != w.Name || !slices.Contains(in["tags"].([]any), any(w.Mark)) {
		t.Errorf("%v", in)
	}
}

func (c *linodeCopy) answer(w http.ResponseWriter, status int, x any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(x)
}

func (c *linodeCopy) no(w http.ResponseWriter, status int, field, reason string) {
	e := map[string]any{"reason": reason}
	if field != "" {
		e["field"] = field
	}
	c.answer(w, status, map[string]any{"errors": []any{e}})
}

func (c *linodeCopy) list(w http.ResponseWriter, r *http.Request, all []map[string]any) {
	number := func(name string, or int) int {
		if s := r.URL.Query().Get(name); s != "" {
			n, err := strconv.Atoi(s)
			if err != nil {
				return -1
			}
			return n
		}
		return or
	}
	page, size := number("page", 1), number("page_size", 100)
	if size < 25 || size > 500 || page < 1 {
		c.no(w, 400, "page_size", "Must be 25-500")
		return
	}
	size = min(size, c.page)
	from := min((page-1)*size, len(all))
	data := all[from:min(from+size, len(all))]
	if data == nil {
		data = []map[string]any{}
	}
	c.answer(w, 200, map[string]any{"data": data, "page": page, "pages": max(1, (len(all)+size-1)/size), "results": len(all)})
}

func (c *linodeCopy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	defer c.mu.Unlock()
	// These are open to everybody. The list of images is too, but whoever sends a key needs the right for it.
	open := r.Method == "GET" && (strings.HasPrefix(r.URL.Path, "/regions") || r.URL.Path == "/linode/types" || r.URL.Path == "/images")
	scopes := map[string]string{"Bearer " + linodeGood: "linodes:read_write", "Bearer " + linodeRead: "linodes:read_only"}[r.Header.Get("Authorization")]
	if open && r.Header.Get("Authorization") == "" {
		scopes = "unknown"
	}
	if scopes == "" {
		w.Header().Set("X-OAuth-Scopes", "unknown")
		c.no(w, 401, "", "Invalid Token")
		return
	}
	w.Header().Set("X-OAuth-Scopes", scopes)
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	area := map[string]string{"images": "images", "linode": "linodes"}[parts[0]]
	if scopes == "unknown" || r.URL.Path == "/linode/types" {
		area = ""
	}
	if area != "" && !strings.Contains(scopes, area+":read_write") && (r.Method != "GET" || !strings.Contains(scopes, area+":read_only")) {
		c.no(w, 401, "", "Your OAuth token is not authorized to use this endpoint.")
		return
	}
	if c.restricted && area == "linodes" {
		c.no(w, 403, "", "Forbidden")
		return
	}
	if said := c.refuse[r.Method+" "+r.URL.Path]; said != "" {
		c.no(w, 400, "", said)
		return
	}
	switch path := r.URL.Path; {
	case r.Method == "GET" && path == "/regions":
		c.list(w, r, linodeEntries(linodeRegions))
	case r.Method == "GET" && path == "/regions/availability":
		c.list(w, r, c.availability(""))
	case r.Method == "GET" && len(parts) == 3 && parts[0] == "regions" && parts[2] == "availability":
		c.answer(w, 200, c.availability(parts[1]))
	case r.Method == "GET" && path == "/linode/types":
		c.list(w, r, linodeEntries(linodeTypes))
	case r.Method == "GET" && path == "/images":
		c.list(w, r, linodeEntries(linodeImages))
	case r.Method == "GET" && path == "/linode/instances":
		c.list(w, r, c.servers)
	case r.Method == "POST" && path == "/linode/instances":
		c.open(w, r)
	case len(parts) == 3 && parts[0] == "linode" && parts[1] == "instances":
		c.server(w, r, parts[2])
	case r.Method == "GET" && len(parts) == 4 && parts[1] == "instances" && c.has(parts[2]) && parts[3] == "volumes":
		c.list(w, r, slices.DeleteFunc(slices.Clone(c.volumes), func(v map[string]any) bool { return fmt.Sprint(v["linode_id"]) != parts[2] }))
	case r.Method == "GET" && len(parts) == 4 && parts[1] == "instances" && c.has(parts[2]) && parts[3] == "backups":
		c.answer(w, 200, map[string]any{"automatic": []any{map[string]any{"id": 1, "label": nil, "status": "successful", "type": "auto"}}, "snapshot": c.snapshots})
	case r.Method == "GET" && len(parts) == 4 && parts[1] == "instances" && c.has(parts[2]) && parts[3] == "ips":
		public := []map[string]any{{"address": "203.0.113.9", "reserved": false, "type": "ipv4"}}
		for _, a := range c.ips {
			if fmt.Sprint(a["linode_id"]) == parts[2] {
				public = append(public, a)
			}
		}
		none := []any{}
		c.answer(w, 200, map[string]any{"ipv4": map[string]any{"public": public, "private": none, "shared": none, "reserved": none, "vpc": none}, "ipv6": map[string]any{"global": none}})
	default:
		c.no(w, 404, "", "Not found")
	}
}

var (
	linodeLabels = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]*[a-zA-Z0-9]$`)
	linodeFields = strings.Fields("region type image label tags authorized_keys authorized_users root_pass booted backups_enabled metadata interface_generation network_helper interfaces firewall_id disk_encryption private_ip")
)

func (c *linodeCopy) open(w http.ResponseWriter, r *http.Request) {
	var in map[string]any
	if json.NewDecoder(r.Body).Decode(&in) != nil {
		c.no(w, 400, "", "Invalid JSON")
		return
	}
	for f := range in {
		if !slices.Contains(linodeFields, f) {
			c.no(w, 400, f, "Unknown field")
			return
		}
	}
	text := func(f string) string { s, _ := in[f].(string); return s }
	has := func(all []map[string]any, f string) map[string]any {
		i := slices.IndexFunc(all, func(x map[string]any) bool { return x["id"] == text(f) })
		if i < 0 {
			return nil
		}
		return all[i]
	}
	region, size, image := has(linodeEntries(linodeRegions), "region"), has(linodeEntries(linodeTypes), "type"), has(linodeEntries(linodeImages), "image")
	for f, x := range map[string]map[string]any{"region": region, "type": size, "image": image} {
		if x == nil {
			c.no(w, 400, f, f+" is not valid")
			return
		}
	}
	if c.soldOut[text("region")+" "+text("type")] {
		c.no(w, 400, "type", "This plan cannot be deployed in this region.")
		return
	}
	label := text("label")
	if len(label) < 3 || len(label) > 64 || !linodeLabels.MatchString(label) || strings.Contains(label, "--") {
		c.no(w, 400, "label", "Label is not valid")
		return
	}
	if slices.ContainsFunc(c.servers, func(s map[string]any) bool { return s["label"] == label }) {
		c.no(w, 400, "label", "Label must be unique among your linodes")
		return
	}
	if p := text("root_pass"); in["root_pass"] != nil && (len(p) < 11 || len(p) > 128 || strings.ContainsAny(p, `\"`)) {
		c.no(w, 400, "root_pass", "Password does not meet strength requirement")
		return
	}
	keys, _ := in["authorized_keys"].([]any)
	for _, k := range keys {
		if s, _ := k.(string); !strings.HasPrefix(s, "ssh-ed25519 ") && !strings.HasPrefix(s, "ssh-rsa ") {
			c.no(w, 400, "authorized_keys", "SSH Key 1 key-type must be one of ssh-dss, ssh-rsa, ssh-ed25519")
			return
		}
	}
	if len(keys) == 0 && in["root_pass"] == nil {
		c.no(w, 400, "root_pass", "root_pass is required")
		return
	}
	tags, _ := in["tags"].([]any)
	for _, x := range tags {
		if s, _ := x.(string); len(s) < 3 || len(s) > 50 {
			c.no(w, 400, "tags", "Length must be 3-50 characters")
			return
		}
	}
	if m, ok := in["metadata"].(map[string]any); ok {
		s, _ := m["user_data"].(string)
		raw, err := base64.StdEncoding.DecodeString(s)
		if err != nil || len(raw) > 65535 || !slices.Contains(image["capabilities"].([]any), any("cloud-init")) || !slices.Contains(region["capabilities"].([]any), any("Metadata")) {
			c.no(w, 400, "metadata.user_data", "user_data is not valid")
			return
		}
	}
	kind := text("interface_generation")
	if kind == "" {
		kind = map[bool]string{true: "linode", false: "legacy_config"}[strings.HasPrefix(c.setting, "linode")]
	}
	if c.setting == "legacy_config_only" && kind == "linode" || c.setting == "linode_only" && kind == "legacy_config" {
		c.no(w, 400, "interface_generation", "This interface type is not allowed by your account settings")
		return
	}
	nets, _ := in["interfaces"].([]any)
	switch {
	case kind == "linode" && (len(nets) != 1 || in["firewall_id"] != nil):
		c.no(w, 400, "interfaces", "One interface is required")
		return
	case kind == "linode":
		// The account has no default firewall, so one has to be named, or -1 for none.
		n, _ := nets[0].(map[string]any)
		public, _ := n["public"].(map[string]any)
		if public["ipv4"] == nil && public["ipv6"] == nil {
			c.no(w, 400, "interfaces[0].public", "At least one IPv4 or IPv6 configuration is required")
			return
		}
		if n["firewall_id"] != float64(-1) {
			c.no(w, 400, "interfaces[0].firewall_id", "firewall_id is required")
			return
		}
	case in["network_helper"] != nil:
		c.no(w, 400, "network_helper", "Only for Linode interfaces")
		return
	}
	if c.backups { // the setting of the account wins
		in["backups_enabled"] = true
	}
	c.next++
	s := map[string]any{"id": c.next, "label": label, "region": region["id"], "type": size["id"], "image": image["id"], "tags": tags, "status": "provisioning",
		"ipv4": []string{"192.168.133.234", "203.0.113." + strconv.Itoa(c.next-90)}, "ipv6": "2001:db8::1/128", "has_user_data": in["metadata"] != nil, "interface_generation": kind,
		"backups": map[string]any{"enabled": in["backups_enabled"] == true}, "hypervisor": "kvm", "lke_cluster_id": nil, "created": "2018-01-01T00:01:01"}
	c.servers, c.sent = append(c.servers, s), append(c.sent, in)
	c.answer(w, 200, s)
}

func (c *linodeCopy) has(id string) bool {
	return slices.ContainsFunc(c.servers, func(s map[string]any) bool { return fmt.Sprint(s["id"]) == id })
}

func (c *linodeCopy) server(w http.ResponseWriter, r *http.Request, id string) {
	i := slices.IndexFunc(c.servers, func(s map[string]any) bool { return fmt.Sprint(s["id"]) == id })
	if i < 0 {
		c.no(w, 404, "", "Not found")
		return
	}
	s := c.servers[i]
	switch r.Method {
	case "GET":
		switch s["status"] {
		case "provisioning":
			s["status"] = "booting"
		case "booting":
			s["status"] = "running"
		case "deleting":
			c.servers = slices.Delete(c.servers, i, i+1)
			for _, x := range append(slices.Clone(c.volumes), c.ips...) {
				if fmt.Sprint(x["linode_id"]) == id {
					x["linode_id"], x["assigned_entity"] = nil, nil
				}
			}
		}
		c.answer(w, 200, s)
	case "DELETE":
		if s["status"] == "deleting" {
			c.no(w, 400, "", "This Linode is already being deleted.")
			return
		}
		if c.busy > 0 {
			c.busy--
			c.no(w, 400, "", "Linode busy.")
			return
		}
		s["status"] = "deleting"
		c.answer(w, 200, map[string]any{})
	default:
		c.no(w, 405, "", "Method Not Allowed")
	}
}

func linodeTrial() trial {
	return trial{kind: linode, good: key{"token": linodeGood}, wrong: key{"token": "wrong-7f8091a2b3c4"}, serve: func(t *testing.T) replica { return newLinodeCopy(t) }}
}

func openLinode(t *testing.T) (company, *linodeCopy) {
	c, r := linodeTrial().open(t, key{"token": linodeGood}, nil)
	return c, r.(*linodeCopy)
}

func TestLinode(t *testing.T) { linodeTrial().run(t) }

func wantCode(t *testing.T, err error, code string) {
	t.Helper()
	var told *core.Error
	if !errors.As(err, &told) || told.Code != code {
		t.Errorf("want %s, got %v", code, err)
	}
}

func TestLinodeRights(t *testing.T) {
	c, _ := linodeTrial().open(t, key{"token": linodeRead}, nil)
	wantCode(t, c.check(t.Context()), "key_rights")
	_, err := c.create(t.Context(), ordered)
	wantCode(t, err, "key_rights") // a 401 like that of a wrong token, only the words differ

	c, r := openLinode(t)
	r.restricted = true
	wantCode(t, c.check(t.Context()), "key_rights")
}

func TestLinodeOffers(t *testing.T) {
	c, r := openLinode(t)
	r.soldOut["us-east g6-standard-1"] = true
	o, err := c.offers(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	o.tidy()
	var sizes, systems, places []string
	for _, s := range o.Sizes {
		sizes = append(sizes, s.ID)
	}
	for _, s := range o.Systems {
		systems = append(systems, s.ID)
	}
	for _, p := range o.Places {
		places = append(places, p.ID+" "+p.Name+" "+p.Country)
	}
	if got := strings.Join(sizes, " "); got != "g6-nanode-1 g6-standard-1 g8-dedicated-4-2" {
		t.Errorf("sizes: %s", got)
	}
	if got := strings.Join(systems, " "); got != "ubuntu-26.04 ubuntu-24.04 debian-13 debian-12" {
		t.Errorf("systems: %s", got)
	}
	if got := strings.Join(places, "|"); got != "br-gru Sao Paulo BR|de-fra-2 Frankfurt 2 DE|us-east Newark, NJ US" {
		t.Errorf("places: %s", got)
	}
	nano, g8 := o.Sizes[0], o.Sizes[2]
	if nano.Memory != gb || nano.Disk != 25*gb || nano.Own || !g8.Own {
		t.Errorf("%+v %+v", nano, g8)
	}
	if p := nano.Prices["us-east"]; p != (Price{"5.00", "0.0075"}) {
		t.Errorf("%+v", p)
	}
	if p := nano.Prices["br-gru"]; p != (Price{"7.00", "0.0105"}) {
		t.Errorf("a place with a price of its own: %+v", p)
	}
	if p := g8.Prices["us-east"]; p != (Price{"51.10", "0.07"}) {
		t.Errorf("by the hour only: %+v", p)
	}
	if p := g8.Prices["br-gru"]; p != (Price{"71.54", "0.098"}) {
		t.Errorf("by the hour only, with a price of its own: %+v", p)
	}
	if _, ok := o.Sizes[1].Prices["us-east"]; ok {
		t.Error("offers what is sold out")
	}
}

func linodeWish() wish {
	w := ordered
	w.Place, w.Size, w.System = "de-fra-2", "g6-nanode-1", "ubuntu-26.04"
	return w
}

func TestLinodeNetworks(t *testing.T) {
	for setting, want := range map[string]string{"legacy_config_only": "legacy_config", "legacy_config_default_but_linode_allowed": "linode", "linode_only": "linode"} {
		c, r := openLinode(t)
		r.setting = setting
		if _, err := c.create(t.Context(), linodeWish()); err != nil {
			t.Fatalf("%s: %v", setting, err)
		}
		r.got(t, linodeWish())
		if len(r.servers) != 1 || r.servers[0]["interface_generation"] != want {
			t.Errorf("%s: %v", setting, r.servers)
		}
		if want == "legacy_config" && r.sent[0]["firewall_id"] != float64(-1) {
			t.Error("the default firewall of the account may keep visitors out")
		}
	}
}

func TestLinodeAddress(t *testing.T) {
	c, _ := openLinode(t)
	if m, err := c.create(t.Context(), linodeWish()); err != nil || !strings.HasPrefix(m.Address, "203.0.113.") {
		t.Errorf("%+v %v", m, err)
	}
}

func TestLinodeNames(t *testing.T) {
	for name, want := range map[string]string{"shop-1": "shop-1", "a--b---c": "a-b-c", "-shop-": "shop", "ab": ordered.Mark} {
		c, r := openLinode(t)
		w := linodeWish()
		w.Name = name
		if _, err := c.create(t.Context(), w); err != nil || r.servers[0]["label"] != want {
			t.Errorf("%s: %v %v", name, r.servers, err)
		}
	}
}

func TestLinodePasswords(t *testing.T) {
	a, b := linodePassword(), linodePassword()
	if a == b || len(a) < 50 || len(a) > 72 || strings.ContainsAny(a, `\"`) {
		t.Error("the password is not as the company wants it")
	}
}

func TestLinodeRefusals(t *testing.T) {
	c, r := openLinode(t)
	r.soldOut["de-fra-2 g6-nanode-1"] = true
	_, err := c.create(t.Context(), linodeWish())
	wantCode(t, err, "sold_out")

	r.soldOut = map[string]bool{}
	for _, said := range []string{"Account Limit reached. Please open a support ticket.", "A limit on your account is preventing the deployment of the selected service.", "IPv4 quota exceeded in us-east"} {
		r.refuse["POST /linode/instances"] = said
		_, err = c.create(t.Context(), linodeWish())
		wantCode(t, err, "account_limit")
	}
	r.refuse["POST /linode/instances"] = "Something else"
	_, err = c.create(t.Context(), linodeWish())
	wantCode(t, err, "company_refused")
	if err != nil && !strings.Contains(err.Error(), "Something else") {
		t.Error(err)
	}
	if len(r.costs()) > 0 {
		t.Errorf("a refusal left %v", r.costs())
	}
}

// After an answer that is no clear no, the server may exist: create must not send the order again.
func TestLinodeOrdersOnce(t *testing.T) {
	var orders int
	c, _ := linodeTrial().open(t, key{"token": linodeGood}, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if next.(replica).orders(r) {
				orders++
				http.Error(w, `{"errors":[{"reason":"interface timeout"}]}`, 504)
				return
			}
			next.ServeHTTP(w, r)
		})
	})
	_, err := c.create(t.Context(), linodeWish())
	wantCode(t, err, "company_away")
	if orders != 1 {
		t.Errorf("%d orders", orders)
	}
}

func TestLinodeFindOnLaterPages(t *testing.T) {
	c, r := openLinode(t)
	for n := range 7 {
		w := linodeWish()
		w.Name, w.Mark = fmt.Sprint("shop-", n), fmt.Sprint("gocker-order-", n)
		if _, err := c.create(t.Context(), w); err != nil {
			t.Fatal(err)
		}
	}
	for n := range 7 {
		all, err := c.find(t.Context(), fmt.Sprint("gocker-order-", n))
		if err != nil || len(all) != 1 || all[0].ID != fmt.Sprint(r.servers[n]["id"]) {
			t.Errorf("%d: %+v %v", n, all, err)
		}
	}
}

func (c *linodeCopy) attach(server string) {
	id, _ := strconv.Atoi(server)
	c.volumes = []map[string]any{{"id": 1, "label": "others", "linode_id": nil}, {"id": 2, "label": "elsewhere", "linode_id": 7}, {"id": 3, "label": "videos", "linode_id": id}, {"id": 4, "label": "photos", "linode_id": id}, {"id": 5, "label": "music", "linode_id": id}}
	c.ips = []map[string]any{{"address": "192.0.2.141", "reserved": true, "linode_id": id}, {"address": "192.0.2.142", "reserved": true, "linode_id": nil}}
}

// What somebody added to the server at the company holds data nobody can bring back, and would go on costing money
// unseen. So nothing is touched, and people read what to do.
func TestLinodeTouchesNothingOfOthers(t *testing.T) {
	c, r := openLinode(t)
	m, err := c.create(t.Context(), linodeWish())
	if err != nil {
		t.Fatal(err)
	}
	r.attach(m.ID)
	before := r.costs()
	err = c.remove(t.Context(), m.ID)
	wantCode(t, err, "server_has_more")
	for _, name := range []string{"videos", "photos", "music", "192.0.2.141"} {
		if err != nil && !strings.Contains(err.Error(), name) {
			t.Errorf("%s is not named: %v", name, err)
		}
	}
	for _, name := range []string{"others", "elsewhere", "192.0.2.142", "203.0.113.9"} {
		if err != nil && strings.Contains(err.Error(), name) {
			t.Errorf("%s has nothing to do with it: %v", name, err)
		}
	}
	if after := r.costs(); !slices.Equal(before, after) {
		t.Errorf("%v, before %v", after, before)
	}

	// One of the two alone is enough.
	r.volumes = r.volumes[:2]
	wantCode(t, c.remove(t.Context(), m.ID), "server_has_more")
	r.ips = r.ips[1:]
	if err := c.remove(t.Context(), m.ID); err != nil {
		t.Fatal(err)
	}
	if left := strings.Join(r.costs(), " "); left != "volume 1 volume 2 address 192.0.2.142" {
		t.Errorf("left: %s", left)
	}
}

// A snapshot taken by hand lies among the backups, which the company deletes together with the server.
func TestLinodeKeepsASnapshot(t *testing.T) {
	for _, state := range []string{"current", "in_progress"} {
		c, r := openLinode(t)
		r.backups = true
		m, err := c.create(t.Context(), linodeWish())
		if err != nil {
			t.Fatal(err)
		}
		r.snapshots = map[string]any{"current": nil, "in_progress": nil}
		r.snapshots[state] = map[string]any{"id": 2, "label": "before-update", "status": "successful", "type": "snapshot"}
		err = c.remove(t.Context(), m.ID)
		wantCode(t, err, "server_has_snapshot")
		if len(r.servers) != 1 || !strings.Contains(fmt.Sprint(err), "before-update") {
			t.Errorf("%s: %d servers, %v", state, len(r.servers), err)
		}
		r.snapshots[state] = nil
		if err := c.remove(t.Context(), m.ID); err != nil || len(r.costs()) > 0 {
			t.Errorf("%s: %v, still costs money: %v", state, err, r.costs())
		}
	}
}

func TestLinodeRemoveWaits(t *testing.T) {
	c, r := openLinode(t)
	m, err := c.create(t.Context(), linodeWish())
	if err != nil {
		t.Fatal(err)
	}
	r.busy = 2
	if err := c.remove(t.Context(), m.ID); err != nil || len(r.costs()) > 0 {
		t.Errorf("%v %v", r.costs(), err)
	}
}

// The first try was cut off after the company had begun. The second only waits for the end.
func TestLinodeRemoveGoesOn(t *testing.T) {
	c, r := openLinode(t)
	m, err := c.create(t.Context(), linodeWish())
	if err != nil {
		t.Fatal(err)
	}
	r.servers[0]["status"] = "deleting"
	if err := c.remove(t.Context(), m.ID); err != nil || len(r.costs()) > 0 {
		t.Errorf("%v %v", r.costs(), err)
	}
}

func TestLinodeLocked(t *testing.T) {
	c, r := openLinode(t)
	m, err := c.create(t.Context(), linodeWish())
	if err != nil {
		t.Fatal(err)
	}
	r.refuse["DELETE /linode/instances/"+m.ID] = "This Linode has a cannot_delete lock."
	wantCode(t, c.remove(t.Context(), m.ID), "company_refused")
	if len(r.costs()) != 1 {
		t.Error(r.costs())
	}
}
