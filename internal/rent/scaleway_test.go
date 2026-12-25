package rent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/boracomet/gocker/internal/core"
)

const (
	scwSecret  = "11111111-2222-4333-8444-555555555555"
	scwProject = "b4bd99e0-b389-11ed-afa1-0242ac120002"
)

// scwCopy answers like the Instance API v1, the Block Storage API v1, the Marketplace API v2 and the Product Catalog
// API v2alpha1. The types, the prices and the refusal of a wrong key are what the open part of the API said on
// 2026-12-25.
type scwCopy struct {
	*http.ServeMux
	sync.Mutex
	t       *testing.T
	last    int
	servers map[string]*scwServer
	disks   map[string]*scwDisk
	ips     map[string]*scwIP
	groups  map[string]map[string]any
	rules   map[string][]map[string]any
	syncing map[string]int                         // refusals until a group has let go of its server
	refuse  map[string]func(w http.ResponseWriter) // by the pattern of a request
}

type scwServer struct {
	zone, state string
	asked       map[string]any
	script      string
	began       bool
	wait        int // answers until the state is reached
	local       []string
}

type scwDisk struct {
	zone, name, server, status string
	size                       float64
	wait                       int
}

type scwIP struct {
	zone, address, server string
	tags                  []any
}

func scwNo(w http.ResponseWriter, status int, kind, message string) {
	scwSay(w, status, map[string]any{"type": kind, "message": message})
}

func scwSay(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

var scwTypes = map[string]string{
	"DEV1-S":           `{"arch":"x86_64","ncpus":2,"ram":2147483648,"gpu":0,"hourly_price":0.0,"monthly_price":0.0,"capabilities":{"block_storage":true},"end_of_service":false,"sku":"/instance/server/dev1_s/%s"}`,
	"BASIC2-A2C-4G":    `{"arch":"arm64","ncpus":2,"ram":4294967296,"gpu":0,"hourly_price":0.0,"monthly_price":0.0,"capabilities":{"block_storage":true},"end_of_service":false,"sku":"/instance/server/basic2_a2c_4g/%s"}`,
	"POP2-2C-8G":       `{"arch":"x86_64","ncpus":2,"ram":8589934592,"gpu":0,"hourly_price":0.0,"monthly_price":0.0,"capabilities":{"block_storage":true},"end_of_service":false,"sku":"/instance/server/pop2_2c_8g/%s"}`,
	"POP2-2C-8G-WIN":   `{"arch":"x86_64","ncpus":2,"ram":8589934592,"gpu":0,"hourly_price":0.0,"monthly_price":0.0,"capabilities":{"block_storage":true},"end_of_service":false,"sku":"/instance/server/pop2_2c_8g_win/%s"}`,
	"POP2-HC-2C-4G":    `{"arch":"x86_64","ncpus":2,"ram":4294967296,"gpu":0,"hourly_price":0.0,"monthly_price":0.0,"capabilities":{"block_storage":true},"end_of_service":false,"sku":"/instance/server/pop2_hc_2c_4g/%s"}`,
	"L4-1-24G":         `{"arch":"x86_64","ncpus":8,"ram":51539607552,"gpu":1,"hourly_price":0.0,"monthly_price":0.0,"capabilities":{"block_storage":true},"end_of_service":false,"sku":"/instance/server/l4_1_24g/%s"}`,
	"PRO2-L":           `{"arch":"x86_64","ncpus":32,"ram":137438953472,"gpu":0,"hourly_price":0.0,"monthly_price":0.0,"capabilities":{"block_storage":true},"end_of_service":false,"sku":"/instance/server/pro2_l/%s"}`,
	"STARDUST1-S":      `{"arch":"x86_64","ncpus":1,"ram":1073741824,"gpu":0,"hourly_price":0.0,"monthly_price":0.0,"capabilities":{"block_storage":true},"end_of_service":true,"sku":"/instance/server/stardust1_s/%s"}`,
	"STANDARD3-X2C-8G": `{"arch":"x86_64","ncpus":2,"ram":8589934592,"gpu":0,"hourly_price":0.0,"monthly_price":0.0,"capabilities":{"block_storage":true},"end_of_service":false,"sku":"/instance/server/no_price/%s"}`,
}

// scwStock: in fr-par-1 PRO2-L was in shortage.
func scwStock(zone, id string) string {
	switch {
	case id == "PRO2-L" && zone == "fr-par-1":
		return "shortage"
	case id == "POP2-2C-8G":
		return "scarce"
	}
	return "available"
}

func scwProducts(zone string) (out []any) {
	add := func(sku, unit, usual string, nanos int, shared bool) {
		out = append(out, map[string]any{"sku": sku + zone, "locality": map[string]any{"zone": zone}, "status": "general_availability",
			"price":           map[string]any{"retail_price": map[string]any{"currency_code": "EUR", "units": nanos / 1e9, "nanos": nanos % 1e9}},
			"properties":      map[string]any{"hardware": map[string]any{"cpu": map[string]any{"shared": shared}}, "instance": map[string]any{"range": usual}},
			"unit_of_measure": map[string]any{"unit": unit, "size": 1}})
	}
	for n := range 130 { // the rest of the catalog
		add(fmt.Sprintf("/something/else/%d/", n), "hour", "", 1000000, false)
	}
	add("/instance/server/dev1_s/", "hour", "Development", 8976000, true)
	add("/instance/server/basic2_a2c_4g/", "hour", "General Purpose", 23000000, true)
	add("/instance/server/pop2_2c_8g/", "hour", "General Purpose", 73500000, false)
	add("/instance/server/pop2_2c_8g_win/", "hour", "General Purpose", 182300000, false)
	add("/instance/server/pop2_hc_2c_4g/", "hour", "Specialized", 53200000, false)
	add("/instance/server/l4_1_24g/", "minute", "GPU", 13125000, false)
	add("/instance/server/pro2_l/", "hour", "General Purpose", 894540000, true)
	add("/instance/server/stardust1_s/", "hour", "Development", 600000, true)
	add("/storage/block/volume-low-latency-5k/", "gigabyte", "", 129999, false)
	add("/storage/block/volume-low-latency-15k/", "gigabyte", "", 177000, false)
	if zone != "it-mil-1" { // one place has no price for an address, as it was in Milan 2
		add("/network/ipam/ipv4/", "ip", "", 5000000, false)
	}
	return out
}

// scwZone knows the zones in the description of the Instance API v1.
func scwZone(zone string) bool {
	return slices.Contains([]string{"fr-par-1", "fr-par-2", "fr-par-3", "nl-ams-1", "nl-ams-2", "nl-ams-3", "pl-waw-1", "pl-waw-2", "pl-waw-3", "it-mil-1"}, zone)
}

// page cuts a list as the two families of the API do: per_page there, page_size here, never more than 100.
func scwPage[T any](r *http.Request, size string, all []T) []T {
	n, _ := strconv.Atoi(r.URL.Query().Get(size))
	if n < 1 {
		n = 50
	}
	n = min(n, 100)
	p, _ := strconv.Atoi(r.URL.Query().Get("page"))
	from := min(max(p-1, 0)*n, len(all))
	return all[from:min(from+n, len(all))]
}

func scwKeys[T any](r *http.Request, all map[string]T) map[string]T {
	out := map[string]T{}
	for _, id := range scwPage(r, "per_page", slices.Sorted(maps.Keys(all))) {
		out[id] = all[id]
	}
	return out
}

func scwTagged(r *http.Request, tags []any) bool {
	for want := range strings.SplitSeq(r.URL.Query().Get("tags"), ",") {
		if want != "" && !slices.Contains(tags, any(want)) {
			return false
		}
	}
	return true
}

func newScwCopy(t *testing.T) *scwCopy {
	c := &scwCopy{ServeMux: http.NewServeMux(), t: t, servers: map[string]*scwServer{}, disks: map[string]*scwDisk{}, ips: map[string]*scwIP{},
		groups: map[string]map[string]any{}, rules: map[string][]map[string]any{}, syncing: map[string]int{}, refuse: map[string]func(http.ResponseWriter){}}
	open := func(pattern string, f http.HandlerFunc) {
		c.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			c.Lock()
			defer c.Unlock()
			if zone := r.PathValue("zone"); zone != "" && !scwZone(zone) {
				scwSay(w, 400, map[string]any{"message": "unknown zone in path"})
				return
			}
			if no := c.refuse[pattern]; no != nil {
				no(w)
				return
			}
			f(w, r)
		})
	}
	locked := func(pattern string, f http.HandlerFunc) {
		open(pattern, func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("X-Auth-Token") != scwSecret {
				scwSay(w, 401, map[string]any{"message": "authentication is denied", "method": "api_key", "reason": "not_found", "type": "denied_authentication"})
				return
			}
			f(w, r)
		})
	}
	read := func(w http.ResponseWriter, r *http.Request, need ...string) map[string]any {
		var in map[string]any
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil || r.Header.Get("Content-Type") != "application/json" {
			scwNo(w, 400, "invalid_request_error", "body")
			return nil
		}
		for _, f := range need {
			if in[f] == nil || in[f] == "" {
				scwNo(w, 400, "invalid_request_error", f+" is missing")
				return nil
			}
		}
		if p, ok := in["project"]; ok && p != scwProject {
			scwNo(w, 403, "permissions_denied", "insufficient permissions")
			return nil
		}
		return in
	}
	gone := func(w http.ResponseWriter) { scwNo(w, 404, "unknown_resource", "resource is not found") }
	const in = "/instance/v1/zones/{zone}/"

	open("GET /marketplace/v2/images", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("include_eol") != "false" {
			scwNo(w, 400, "invalid_arguments", "include_eol is required")
			return
		}
		var all []any
		for _, i := range [][2]string{{"almalinux_10", "AlmaLinux 10"}, {"debian_bullseye", "Debian 11 (Bullseye)"}, {"debian_bookworm", "Debian 12 (Bookworm)"}, {"debian_trixie", "Debian 13 (Trixie)"},
			{"ubuntu_focal", "Ubuntu 20.04 Focal Fossa"}, {"ubuntu_noble", "Ubuntu 24.04 Noble Numbat"}, {"ubuntu_resolute", "Ubuntu 26.04 Resolute Raccoon"}, {"ubuntu_noble_gpu_os_12", "Ubuntu Noble GPU OS 12"}} {
			all = append(all, map[string]any{"id": "9218d2c4-9de4-483d-85cb-0a0bcf85c1e8", "label": i[0], "name": i[1], "valid_until": nil})
		}
		scwSay(w, 200, map[string]any{"images": scwPage(r, "page_size", all), "total_count": len(all)})
	})
	open("GET /product-catalog/v2alpha1/public-catalog/products", func(w http.ResponseWriter, r *http.Request) {
		all := scwProducts(r.URL.Query().Get("zone"))
		scwSay(w, 200, map[string]any{"products": scwPage(r, "page_size", all), "total_count": len(all)})
	})
	open("GET "+in+"products/servers", func(w http.ResponseWriter, r *http.Request) {
		all := map[string]any{}
		for id, text := range scwTypes {
			all[id] = json.RawMessage(fmt.Sprintf(text, r.PathValue("zone")))
		}
		for n := range 110 {
			all[fmt.Sprintf("A-OTHER-%d", n)] = map[string]any{"arch": "x86_64", "sku": "/none"}
		}
		scwSay(w, 200, map[string]any{"servers": scwKeys(r, all)})
	})
	open("GET "+in+"products/servers/availability", func(w http.ResponseWriter, r *http.Request) {
		all := map[string]any{}
		for id := range scwTypes {
			all[id] = map[string]any{"availability": scwStock(r.PathValue("zone"), id)}
		}
		for n := range 110 {
			all[fmt.Sprintf("A-OTHER-%d", n)] = map[string]any{"availability": "available"}
		}
		scwSay(w, 200, map[string]any{"servers": scwKeys(r, all)})
	})

	locked("GET "+in+"servers", func(w http.ResponseWriter, r *http.Request) {
		all := []any{}
		for _, id := range slices.Sorted(maps.Keys(c.servers)) {
			if s := c.servers[id]; s.zone == r.PathValue("zone") && scwTagged(r, s.asked["tags"].([]any)) {
				all = append(all, c.show(id))
			}
		}
		scwSay(w, 200, map[string]any{"servers": scwPage(r, "per_page", all)})
	})
	locked("POST "+in+"servers", func(w http.ResponseWriter, r *http.Request) {
		q := read(w, r, "name", "commercial_type", "project", "image")
		if q == nil {
			return
		}
		zone := r.PathValue("zone")
		root, _ := q["volumes"].(map[string]any)["0"].(map[string]any)
		size, _ := root["size"].(float64)
		if scwTypes[q["commercial_type"].(string)] == "" || !strings.Contains("ubuntu_noble ubuntu_resolute debian_bookworm debian_trixie", q["image"].(string)) ||
			root["volume_type"] != "sbs_volume" || size < 10e9 || int64(size)%512 != 0 {
			scwNo(w, 400, "invalid_request_error", fmt.Sprintf("order: %v", q))
			return
		}
		if g := q["security_group"]; g != nil && c.groups[g.(string)] == nil {
			gone(w)
			return
		}
		id := c.next("server")
		c.servers[id] = &scwServer{zone: zone, state: "stopped", asked: q}
		// The description names volume_type, size and boot for a disk from an image, and not its name.
		c.disks[c.next("disk")] = &scwDisk{zone: zone, name: "Ubuntu 26.04 Resolute Raccoon_sbs_volume_0", server: id, status: "in_use", size: size}
		if q["dynamic_ip_required"] != false {
			c.ips[c.next("ip")] = &scwIP{zone: zone, address: "51.15.0.9", server: id}
		}
		scwSay(w, 201, map[string]any{"server": c.show(id)})
	})
	one := func(f func(w http.ResponseWriter, r *http.Request, id string, s *scwServer)) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			id := r.PathValue("id")
			if s := c.servers[id]; s != nil && s.zone == r.PathValue("zone") {
				f(w, r, id, s)
				return
			}
			gone(w)
		}
	}
	end := func(id string) {
		if g, ok := c.servers[id].asked["security_group"].(string); ok {
			c.syncing[g] = 2
		}
		delete(c.servers, id)
		for _, d := range c.disks { // it is detached, and needs a moment for that
			if d.server == id {
				d.server, d.wait = "", 2
			}
		}
		for _, ip := range c.ips {
			if ip.server == id {
				ip.server = ""
			}
		}
	}
	locked("GET "+in+"servers/{id}", one(func(w http.ResponseWriter, _ *http.Request, id string, s *scwServer) {
		if s.wait--; s.wait == 0 {
			switch s.state {
			case "starting":
				s.state = "running"
			case "stopping":
				end(id)
				gone(w)
				return
			}
		}
		scwSay(w, 200, map[string]any{"server": c.show(id)})
	}))
	locked("DELETE "+in+"servers/{id}", one(func(w http.ResponseWriter, _ *http.Request, id string, s *scwServer) {
		if s.state != "stopped" {
			scwNo(w, 400, "invalid_request_error", "server should be stopped")
			return
		}
		end(id)
		w.WriteHeader(204)
	}))
	locked("PATCH "+in+"servers/{id}/user_data/{key}", one(func(w http.ResponseWriter, r *http.Request, _ string, s *scwServer) {
		raw, _ := io.ReadAll(r.Body)
		if r.PathValue("key") != "cloud-init" || s.state != "stopped" {
			c.t.Errorf("user data %s while %s", r.PathValue("key"), s.state)
		}
		s.script = string(raw)
		w.WriteHeader(204)
	}))
	locked("POST "+in+"servers/{id}/action", one(func(w http.ResponseWriter, r *http.Request, _ string, s *scwServer) {
		q := read(w, r, "action")
		switch {
		case q == nil:
			return
		case q["action"] == "poweron" && s.state == "stopped":
			s.state, s.wait, s.began = "starting", 3, true
		case q["action"] == "terminate" && (s.state == "running" || s.state == "stopped in place"):
			s.state, s.wait = "stopping", 3
		default:
			scwNo(w, 400, "invalid_request_error", fmt.Sprintf("%v while %s", q["action"], s.state))
			return
		}
		scwSay(w, 202, map[string]any{"task": map[string]any{"id": c.next("task"), "status": "pending"}})
	}))

	locked("GET "+in+"ips", func(w http.ResponseWriter, r *http.Request) {
		all := []any{}
		for _, id := range slices.Sorted(maps.Keys(c.ips)) {
			if ip := c.ips[id]; ip.zone == r.PathValue("zone") && scwTagged(r, ip.tags) {
				all = append(all, map[string]any{"id": id, "address": ip.address, "tags": ip.tags})
			}
		}
		scwSay(w, 200, map[string]any{"ips": scwPage(r, "per_page", all)})
	})
	locked("POST "+in+"ips", func(w http.ResponseWriter, r *http.Request) {
		q := read(w, r, "project", "type", "tags")
		if q == nil {
			return
		}
		server, _ := q["server"].(string)
		if q["type"] != "routed_ipv4" || c.servers[server] == nil {
			scwNo(w, 400, "invalid_request_error", "type or server")
			return
		}
		id := c.next("ip")
		c.ips[id] = &scwIP{zone: r.PathValue("zone"), address: "51.15.0.7", server: server, tags: q["tags"].([]any)}
		scwSay(w, 201, map[string]any{"ip": map[string]any{"id": id, "address": "51.15.0.7", "tags": q["tags"]}})
	})
	locked("DELETE "+in+"ips/{id}", func(w http.ResponseWriter, r *http.Request) {
		if c.ips[r.PathValue("id")] == nil {
			gone(w)
			return
		}
		delete(c.ips, r.PathValue("id"))
		w.WriteHeader(204)
	})

	locked("GET /block/v1/zones/{zone}/volumes", func(w http.ResponseWriter, r *http.Request) {
		if p := r.URL.Query().Get("project_id"); p != scwProject {
			scwNo(w, 403, "permissions_denied", "insufficient permissions")
			return
		}
		if r.URL.Query().Get("include_deleted") != "false" {
			scwNo(w, 400, "invalid_arguments", "include_deleted is required")
			return
		}
		all := []any{}
		for _, id := range slices.Sorted(maps.Keys(c.disks)) {
			d := c.disks[id]
			if d.zone != r.PathValue("zone") {
				continue
			}
			if d.wait--; d.wait == 0 && d.server == "" {
				if d.status == "deleting" {
					delete(c.disks, id)
					continue
				}
				d.status = "available"
			}
			all = append(all, map[string]any{"id": id, "name": d.name, "status": d.status, "size": d.size, "tags": []any{}})
		}
		scwSay(w, 200, map[string]any{"volumes": scwPage(r, "page_size", all), "total_count": len(all)})
	})
	locked("GET /block/v1/zones/{zone}/volumes/{id}", func(w http.ResponseWriter, r *http.Request) {
		if d := c.disks[r.PathValue("id")]; d != nil {
			scwSay(w, 200, map[string]any{"id": r.PathValue("id"), "name": d.name, "status": d.status, "size": d.size})
			return
		}
		gone(w)
	})
	locked("PATCH /block/v1/zones/{zone}/volumes/{id}", func(w http.ResponseWriter, r *http.Request) {
		d, q := c.disks[r.PathValue("id")], read(w, r, "name")
		switch {
		case q == nil:
		case d == nil:
			gone(w)
		default:
			d.name = q["name"].(string)
			scwSay(w, 200, map[string]any{"id": r.PathValue("id"), "name": d.name, "status": d.status, "size": d.size})
		}
	})
	locked("DELETE /block/v1/zones/{zone}/volumes/{id}", func(w http.ResponseWriter, r *http.Request) {
		d := c.disks[r.PathValue("id")]
		switch {
		case d == nil:
			gone(w)
		case d.status != "available":
			scwNo(w, 412, "precondition_failed", "volume is "+d.status)
		default:
			d.status, d.wait = "deleting", 2
			w.WriteHeader(204)
		}
	})

	locked("GET "+in+"security_groups", func(w http.ResponseWriter, r *http.Request) {
		all := []any{}
		for _, id := range slices.Sorted(maps.Keys(c.groups)) {
			tags, _ := c.groups[id]["tags"].([]any)
			if c.groups[id]["zone"] == r.PathValue("zone") && scwTagged(r, tags) {
				all = append(all, c.groups[id])
			}
		}
		scwSay(w, 200, map[string]any{"security_groups": scwPage(r, "per_page", all)})
	})
	locked("POST "+in+"security_groups", func(w http.ResponseWriter, r *http.Request) {
		q := read(w, r, "name", "project")
		if q == nil {
			return
		}
		id := c.next("group")
		q["id"], q["zone"], q["project_default"] = id, r.PathValue("zone"), false
		c.groups[id] = q
		scwSay(w, 201, map[string]any{"security_group": q})
	})
	locked("GET "+in+"security_groups/{id}/rules", func(w http.ResponseWriter, r *http.Request) {
		all := []any{map[string]any{"direction": "outbound", "action": "drop", "protocol": "TCP", "dest_port_from": 25, "editable": false}}
		for _, rule := range c.rules[r.PathValue("id")] {
			all = append(all, rule)
		}
		scwSay(w, 200, map[string]any{"rules": scwPage(r, "per_page", all)})
	})
	locked("PUT "+in+"security_groups/{id}/rules", func(w http.ResponseWriter, r *http.Request) {
		var q struct{ Rules []map[string]any }
		if json.NewDecoder(r.Body).Decode(&q) != nil || c.groups[r.PathValue("id")] == nil {
			gone(w)
			return
		}
		c.rules[r.PathValue("id")] = q.Rules
		scwSay(w, 200, map[string]any{"rules": q.Rules})
	})
	locked("DELETE "+in+"security_groups/{id}", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		for _, s := range c.servers {
			if s.asked["security_group"] == id {
				scwNo(w, 400, "invalid_request_error", "group is in use")
				return
			}
		}
		if c.syncing[id] > 0 {
			c.syncing[id]--
			scwNo(w, 400, "invalid_request_error", "group is in use")
			return
		}
		delete(c.groups, id)
		w.WriteHeader(204)
	})
	return c
}

func (c *scwCopy) next(what string) string {
	c.last++
	return fmt.Sprintf("%s-%08d", what, c.last)
}

func (c *scwCopy) show(id string) map[string]any {
	s := c.servers[id]
	ips, volumes := []any{}, map[string]any{}
	for ip, a := range c.ips {
		if a.server == id {
			ips = append(ips, map[string]any{"id": ip, "address": a.address, "family": "inet", "dynamic": len(a.tags) == 0})
		}
	}
	for disk, d := range c.disks {
		if d.server == id && s.state != "stopping" {
			volumes["0"] = map[string]any{"id": disk, "volume_type": "sbs_volume", "boot": true}
		}
	}
	for n, disk := range s.local {
		volumes[strconv.Itoa(n+1)] = map[string]any{"id": "local-" + disk, "name": disk, "volume_type": "l_ssd"}
	}
	return map[string]any{"id": id, "name": s.asked["name"], "project": s.asked["project"], "state": s.state, "tags": s.asked["tags"], "public_ips": ips, "volumes": volumes, "zone": s.zone}
}

func (c *scwCopy) orders(r *http.Request) bool {
	return r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/servers")
}

func (c *scwCopy) got(t *testing.T, w wish) {
	c.Lock()
	defer c.Unlock()
	if len(c.servers) != 1 {
		t.Fatalf("%d servers", len(c.servers))
	}
	for _, s := range c.servers {
		tags := s.asked["tags"].([]any)
		if !slices.Contains(tags, any(w.Mark)) || !slices.Contains(tags, any("AUTHORIZED_KEY="+strings.ReplaceAll(w.Key, " ", "_"))) {
			t.Errorf("tags %v", tags)
		}
		if s.script != w.Script || !s.began {
			t.Errorf("began %v with the script %q", s.began, s.script)
		}
		if s.zone != w.Place || s.asked["commercial_type"] != w.Size || s.asked["name"] != w.Name || s.asked["image"] != "ubuntu_resolute" {
			t.Errorf("order %v in %s", s.asked, s.zone)
		}
	}
}

func (c *scwCopy) costs() (out []string) {
	c.Lock()
	defer c.Unlock()
	for id := range c.servers {
		out = append(out, "server "+id)
	}
	for id := range c.disks {
		out = append(out, "disk "+id)
	}
	for id := range c.ips {
		out = append(out, "address "+id)
	}
	return out
}

func scwTrial() trial {
	return trial{kind: scalewayKind, good: key{"secret": scwSecret, "project": scwProject}, wrong: key{"secret": "99999999-2222-4333-8444-555555555555", "project": scwProject},
		serve: func(t *testing.T) replica { return newScwCopy(t) }}
}

func scwOpen(t *testing.T) (company, *scwCopy, wish) {
	x := scwTrial()
	c, r := x.open(t, x.good, nil)
	return c, r.(*scwCopy), x.wish(t, c)
}

func scwCode(err error) string {
	var told *core.Error
	errors.As(err, &told)
	if told == nil {
		return ""
	}
	return told.Code
}

func TestScaleway(t *testing.T) { scwTrial().run(t) }

func TestScalewayOffers(t *testing.T) {
	c, _, _ := scwOpen(t)
	o, err := c.offers(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	o.tidy()
	var ids []string
	for _, s := range o.Sizes {
		ids = append(ids, s.ID)
	}
	// No Windows, no graphics card, nothing special, nothing that ends, nothing without a price.
	if fmt.Sprint(ids) != "[DEV1-S BASIC2-A2C-4G POP2-2C-8G PRO2-L]" {
		t.Fatalf("sizes %v", ids)
	}
	// 0.008976 + 0.005 for the address + 20 GB at 0.000129999 = 0.01657598 an hour, times 730.
	dev := o.Sizes[0]
	if p := dev.Prices["fr-par-1"]; p.Hour != "0.01657598" || p.Month != "12.10" || dev.Disk != 20e9 || dev.Own || dev.Arch != "amd64" {
		t.Errorf("%+v", dev)
	}
	// 0.0735 + 0.005 + 80 × 0.000129999
	if pop := o.Sizes[2]; pop.Prices["nl-ams-1"].Hour != "0.08889992" || pop.Prices["nl-ams-1"].Month != "64.90" || !pop.Own {
		t.Errorf("%+v", pop)
	}
	if o.Sizes[1].Arch != "arm64" || o.Sizes[1].Disk != 40e9 {
		t.Errorf("%+v", o.Sizes[1])
	}
	pro := o.Sizes[3].Prices
	if _, ok := pro["fr-par-1"]; ok || len(pro) != 8 {
		t.Errorf("sold out in Paris 1 and without a price for the address in Milan: %v", pro)
	}
	if len(o.Places) != 9 || len(o.Systems) != 4 || o.Systems[0].ID != "ubuntu-26.04" {
		t.Errorf("%v %v", o.Places, o.Systems)
	}
}

// One zone that is away does not close the others, but find must not overlook it.
func TestScalewayZoneAway(t *testing.T) {
	x := scwTrial()
	c, _ := x.open(t, x.good, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.Contains(r.URL.Path, "/pl-waw-2/") {
				http.Error(w, "", 503)
				return
			}
			next.ServeHTTP(w, r)
		})
	})
	if o, err := c.offers(t.Context()); err != nil || len(o.Places) != 8 {
		t.Errorf("%v %v", o.Places, err)
	}
	if _, err := c.find(t.Context(), "gocker-x"); scwCode(err) != "company_away" {
		t.Errorf("find: %v", err)
	}
}

func TestScalewayRights(t *testing.T) {
	c, r, _ := scwOpen(t)
	r.refuse["GET /block/v1/zones/{zone}/volumes"] = func(w http.ResponseWriter) { scwNo(w, 403, "permissions_denied", "insufficient permissions") }
	if err := c.check(t.Context()); scwCode(err) != "key_rights" {
		t.Error(err)
	}
	// An answer that looks different is not taken for an empty list.
	r.refuse["GET /block/v1/zones/{zone}/volumes"] = func(w http.ResponseWriter) { scwSay(w, 200, map[string]any{"items": []any{}}) }
	if err := c.check(t.Context()); scwCode(err) != "company_away" {
		t.Error(err)
	}
}

// Whatever step says no: the reason arrives in our words, and nothing is left that costs money.
func TestScalewayBreaksOff(t *testing.T) {
	const in = "/instance/v1/zones/{zone}/"
	for step, x := range map[string]struct {
		status     int
		kind, said string
		want       string
	}{
		"POST " + in + "servers":                       {403, "quotas_exceeded", "Quota exceeded for this resource.", "account_limit"},
		"POST " + in + "ips":                           {403, "quotas_exceeded", "", "account_limit"},
		"PATCH " + in + "servers/{id}/user_data/{key}": {500, "", "", "company_away"},
		"POST " + in + "servers/{id}/action":           {400, "out_of_stock", "", "sold_out"},
		"PUT " + in + "security_groups/{id}/rules":     {403, "permissions_denied", "insufficient permissions", "key_rights"},
		"GET " + in + "security_groups":                {400, "invalid_request_error", "something else", "company_refused"},
	} {
		t.Run(step, func(t *testing.T) {
			c, r, w := scwOpen(t)
			r.groups["default"] = map[string]any{"id": "default", "zone": w.Place, "project_default": true, "inbound_default_policy": "drop"}
			r.refuse[step] = func(w http.ResponseWriter) { scwNo(w, x.status, x.kind, x.said) }
			if m, err := c.create(t.Context(), w); scwCode(err) != x.want {
				t.Errorf("%+v %v, want %s", m, err, x.want)
			}
			if left := r.costs(); len(left) > 0 {
				t.Errorf("left: %v", left)
			}
			if step != "GET "+in+"security_groups" && len(r.groups) != 1 {
				t.Errorf("groups: %v", r.groups)
			}
		})
	}
}

// The answer about the address is lost, and nobody waits any more: everything is taken away all the same.
func TestScalewayCanceled(t *testing.T) {
	x := scwTrial()
	ctx, cancel := context.WithCancel(t.Context())
	c, r := x.open(t, x.good, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
			if q.Method == "POST" && strings.HasSuffix(q.URL.Path, "/ips") {
				next.ServeHTTP(httptest.NewRecorder(), q)
				cancel()
				panic(http.ErrAbortHandler)
			}
			next.ServeHTTP(w, q)
		})
	})
	w := x.wish(t, c)
	if _, err := c.create(ctx, w); err == nil {
		t.Fatal("no error")
	}
	if left := r.costs(); len(left) > 0 {
		t.Errorf("left: %v", left)
	}
}

// Deleting breaks off after the server is gone. Its disk and its address still lead to an end, with the ID and with the mark.
func TestScalewayLeftBehind(t *testing.T) {
	c, r, w := scwOpen(t)
	m, err := c.create(t.Context(), w)
	if err != nil {
		t.Fatal(err)
	}
	const step = "GET /instance/v1/zones/{zone}/ips"
	r.refuse[step] = func(w http.ResponseWriter) { http.Error(w, "", 502) }
	if err := c.remove(t.Context(), m.ID); scwCode(err) != "company_away" {
		t.Fatal(err)
	}
	delete(r.refuse, step)
	if left := r.costs(); len(left) != 2 {
		t.Fatalf("the test wants a disk and an address: %v", left)
	}
	all, err := c.find(t.Context(), w.Mark)
	if err != nil || len(all) != 1 {
		t.Fatalf("%+v %v", all, err)
	}
	if _, err := c.look(t.Context(), all[0].ID); !errors.Is(err, errGone) {
		t.Error(err)
	}
	if err := c.remove(t.Context(), all[0].ID); err != nil || len(r.costs()) > 0 {
		t.Errorf("%v %v", err, r.costs())
	}
}

// The disk could not be named while it was made. It is named before the server goes, or the server stays.
func TestScalewayDiskWithoutMark(t *testing.T) {
	c, r, w := scwOpen(t)
	const name, ips = "PATCH /block/v1/zones/{zone}/volumes/{id}", "GET /instance/v1/zones/{zone}/ips"
	r.refuse[name] = func(w http.ResponseWriter) { scwNo(w, 409, "transient_state", "volume is creating") }
	m, err := c.create(t.Context(), w)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.remove(t.Context(), m.ID); err == nil || len(r.servers) != 1 {
		t.Fatalf("%v, %d servers", err, len(r.servers))
	}
	delete(r.refuse, name)
	r.refuse[ips] = func(w http.ResponseWriter) { http.Error(w, "", 502) }
	if err := c.remove(t.Context(), m.ID); err == nil || len(r.servers) != 0 {
		t.Fatalf("%v, %d servers", err, len(r.servers))
	}
	delete(r.refuse, ips)
	if err := c.remove(t.Context(), m.ID); err != nil || len(r.costs()) > 0 {
		t.Errorf("%v, left: %v", err, r.costs())
	}
}

// Somebody deletes the server on the pages of the company, and its disk and its address stay there.
func TestScalewayDeletedElsewhere(t *testing.T) {
	c, r, w := scwOpen(t)
	if _, err := c.create(t.Context(), w); err != nil {
		t.Fatal(err)
	}
	clear(r.servers)
	for _, d := range r.disks {
		d.server, d.status = "", "available"
	}
	clear(r.ips) // so that only the name of the disk leads there
	all, err := c.find(t.Context(), w.Mark)
	if err != nil || len(all) != 1 {
		t.Fatalf("%+v %v", all, err)
	}
	if err := c.remove(t.Context(), all[0].ID); err != nil || len(r.costs()) > 0 {
		t.Errorf("%v, left: %v", err, r.costs())
	}
}

// Other disks and servers of the account fill several pages. They are never touched, and ours is found behind them.
func TestScalewayManyOthers(t *testing.T) {
	c, r, w := scwOpen(t)
	for n := range 230 {
		r.disks[fmt.Sprintf("a-%03d", n)] = &scwDisk{zone: w.Place, name: fmt.Sprintf("%s-%d", w.Mark, n), status: "available"}
	}
	for n := range 130 {
		r.servers[fmt.Sprintf("a-%03d", n)] = &scwServer{zone: w.Place, state: "running", asked: map[string]any{"tags": []any{"other"}}}
	}
	m, err := c.create(t.Context(), w)
	if err != nil {
		t.Fatal(err)
	}
	if all, err := c.find(t.Context(), w.Mark); err != nil || len(all) != 1 || all[0].ID != m.ID {
		t.Errorf("%+v %v", all, err)
	}
	if all, err := c.find(t.Context(), "other"); err != nil || len(all) != 130 {
		t.Errorf("%d %v", len(all), err)
	}
	if err := c.remove(t.Context(), m.ID); err != nil {
		t.Fatal(err)
	}
	if len(r.disks) != 230 || len(r.servers) != 130 || len(r.ips) != 0 {
		t.Errorf("%d disks, %d servers, %d addresses", len(r.disks), len(r.servers), len(r.ips))
	}
}

func TestScalewayPorts(t *testing.T) {
	c, r, w := scwOpen(t)
	r.groups["default"] = map[string]any{"id": "default", "zone": w.Place, "project_default": true, "inbound_default_policy": "accept"}
	m, err := c.create(t.Context(), w)
	if err != nil || len(r.groups) != 1 {
		t.Fatalf("a group nobody needs: %v %v", r.groups, err)
	}
	if err := c.remove(t.Context(), m.ID); err != nil {
		t.Fatal(err)
	}
	r.groups["default"]["inbound_default_policy"] = "drop"
	if m, err = c.create(t.Context(), w); err != nil {
		t.Fatal(err)
	}
	_, id, _ := scalewayID(m.ID)
	group := r.servers[id].asked["security_group"].(string)
	var open []any
	for _, rule := range r.rules[group] {
		if rule["action"] == "accept" && rule["direction"] == "inbound" && rule["protocol"] == "TCP" && rule["ip_range"] == "0.0.0.0/0" {
			open = append(open, rule["dest_port_from"])
		}
	}
	if fmt.Sprint(open) != "[22 80 443]" || r.groups[group]["stateful"] != true {
		t.Errorf("open: %v in %v", open, r.groups[group])
	}
	if err := c.remove(t.Context(), m.ID); err != nil || len(r.groups) != 1 || len(r.costs()) > 0 {
		t.Errorf("%v %v %v", err, r.groups, r.costs())
	}
}

// A default group that lets everybody in may still hold a rule that closes one of the ports.
func TestScalewayPortsClosedByRule(t *testing.T) {
	c, r, w := scwOpen(t)
	r.groups["default"] = map[string]any{"id": "default", "zone": w.Place, "project_default": true, "inbound_default_policy": "accept"}
	r.rules["default"] = []map[string]any{{"direction": "inbound", "action": "drop", "protocol": "TCP", "dest_port_from": 22, "editable": true}}
	if _, err := c.create(t.Context(), w); err != nil || len(r.groups) != 2 {
		t.Errorf("%v %v", r.groups, err)
	}
}

// What is busy for a moment does not end the removal: nobody would delete the rest.
func TestScalewayBusy(t *testing.T) {
	for _, step := range []string{"PATCH /block/v1/zones/{zone}/volumes/{id}", "DELETE /block/v1/zones/{zone}/volumes/{id}", "DELETE /instance/v1/zones/{zone}/ips/{id}", "POST /instance/v1/zones/{zone}/servers/{id}/action"} {
		t.Run(step, func(t *testing.T) {
			c, r, w := scwOpen(t)
			m, err := c.create(t.Context(), w)
			if err != nil {
				t.Fatal(err)
			}
			for _, d := range r.disks {
				d.name = "somebody named it anew"
			}
			n := 0
			r.refuse[step] = func(w http.ResponseWriter) {
				if n++; n == 3 {
					delete(r.refuse, step)
				}
				scwNo(w, 409, "transient_state", "busy")
			}
			if err := c.remove(t.Context(), m.ID); err != nil || n != 3 || len(r.costs()) > 0 {
				t.Errorf("%v after %d refusals, left: %v", err, n, r.costs())
			}
		})
	}
}

// "The terminate action will result in the deletion of l_ssd and scratch volumes types."
func TestScalewayKeepsLocalDisks(t *testing.T) {
	c, r, w := scwOpen(t)
	m, err := c.create(t.Context(), w)
	if err != nil {
		t.Fatal(err)
	}
	for range 20 {
		if m, err = c.look(t.Context(), m.ID); err != nil || m.Running {
			break
		}
	}
	had := r.costs()
	for _, s := range r.servers {
		s.local = []string{"videos", "photos"}
	}
	if err := c.remove(t.Context(), m.ID); err == nil || !strings.Contains(err.Error(), "videos, photos") || !m.Running {
		t.Fatalf("%v", err)
	}
	if left := r.costs(); !slices.Equal(left, had) {
		t.Errorf("left %v, want %v", left, had)
	}
	for _, s := range r.servers {
		s.local = nil
	}
	if err := c.remove(t.Context(), m.ID); err != nil || len(r.costs()) > 0 {
		t.Errorf("%v, still costs money: %v", err, r.costs())
	}
}

// The disk list may show the old name for a while. The disk is known by its ID then, also when the last answers about
// the server do not name it any more.
func TestScalewayDiskByID(t *testing.T) {
	c, r, w := scwOpen(t)
	m, err := c.create(t.Context(), w)
	if err != nil {
		t.Fatal(err)
	}
	r.refuse["PATCH /block/v1/zones/{zone}/volumes/{id}"] = func(w http.ResponseWriter) { scwSay(w, 200, map[string]any{}) }
	for _, d := range r.disks {
		d.name = "old"
	}
	if err := c.remove(t.Context(), m.ID); err != nil || len(r.costs()) > 0 {
		t.Errorf("%v, left: %v", err, r.costs())
	}
}

// A key for another project may see the server and still not find its disk and its address.
func TestScalewayOtherProject(t *testing.T) {
	c, r, w := scwOpen(t)
	m, err := c.create(t.Context(), w)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range r.servers {
		s.asked["project"] = "00000000-b389-11ed-afa1-0242ac120002"
	}
	if _, err := c.look(t.Context(), m.ID); scwCode(err) != "other_project" {
		t.Errorf("look: %v", err)
	}
	if err := c.remove(t.Context(), m.ID); scwCode(err) != "other_project" || len(r.costs()) != 3 {
		t.Errorf("remove: %v, left: %v", err, r.costs())
	}
}

// The answer to the order is lost. The server gets its address and its script all the same: without them it would never
// run, and somebody would wait for it.
func TestScalewayLostOrder(t *testing.T) {
	x := scwTrial()
	c, r := x.open(t, x.good, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
			if next.(replica).orders(q) {
				next.ServeHTTP(httptest.NewRecorder(), q)
				panic(http.ErrAbortHandler)
			}
			next.ServeHTTP(w, q)
		})
	})
	w := x.wish(t, c)
	if _, err := c.create(t.Context(), w); err == nil {
		t.Fatal("no error")
	}
	r.got(t, w)
	if all, err := c.find(t.Context(), w.Mark); err != nil || len(all) != 1 || all[0].Address == "" {
		t.Errorf("%+v %v", all, err)
	}
}
