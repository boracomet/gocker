package rent

import (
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
	"sync/atomic"
	"testing"

	"github.com/boracomet/gocker/internal/core"
)

// gcoreCopy is the Cloud API of Gcore as docs.gcore.com/api-reference/cloud describes it. Work goes on with every
// request that arrives: a task is NEW, then RUNNING, then FINISHED.
type gcoreCopy struct {
	t       *testing.T
	mux     *http.ServeMux
	mu      sync.Mutex
	last    int
	things  []*gcoreThing
	tasks   []*gcoreTask
	noBasic bool   // regions without basic VMs
	net     bool   // the lists of prices come without tax
	most    int    // things on one page, 0 = as many as asked for
	refuse  string // the kind of thing nobody may make, with the reason why
	fail    string // the error with which the work on a new server ends
	gone    bool   // no flavor is available any more
	slow    int    // requests before the work on something begins and a list shows it
}

type gcoreThing struct {
	kind, id, name, status string
	region                 int
	tags                   map[string]string
	body                   map[string]any
	on                     string   // the server that uses this port or volume
	parts                  []string // the ports and volumes of a server
}

type gcoreTask struct {
	id, state, fail string
	made            map[string][]string
	begin, end      func()
	kind            string
	wait            int
}

type gcoreObject = map[string]any

func newGcoreCopy(t *testing.T) *gcoreCopy {
	c := &gcoreCopy{t: t, mux: http.NewServeMux()}
	const p = "/cloud/v1/projects/411/"
	for at, f := range map[string]func(http.ResponseWriter, *http.Request){
		"GET /cloud/v1/regions":                             c.regions,
		"GET /cloud/v1/tasks/{id}":                          c.task,
		"GET /cloud/v1/tasks":                               c.working,
		"GET /cloud/v1/images/411/{region}":                 c.images,
		"GET /cloud/v1/ssh_keys/411":                        c.list("ssh_keys"),
		"POST /cloud/v1/ssh_keys/411":                       c.newKey,
		"DELETE /cloud/v1/ssh_keys/411/{id}":                c.drop("ssh_keys"),
		"POST /cloud/v2/security_groups/411/{region}":       c.newGroup,
		"GET /cloud/v1/securitygroups/411/{region}":         c.list("security_groups"),
		"DELETE /cloud/v1/securitygroups/411/{region}/{id}": c.drop("security_groups"),
		"POST /cloud/v1/volumes/411/{region}":               c.newVolume,
		"GET /cloud/v1/volumes/411/{region}":                c.list("volumes"),
		"DELETE /cloud/v1/volumes/411/{region}/{id}":        c.drop("volumes"),
		"POST " + p + "ports":                               c.newPort,
		"GET " + p + "ports":                                c.list("ports"),
		"DELETE " + p + "ports/{id}":                        c.drop("ports"),
		"POST " + p + "instances":                           c.newServer("instances"),
		"GET " + p + "instances":                            c.list("instances"),
		"DELETE " + p + "instances/{id}":                    c.dropServer("instances"),
		"POST " + p + "basic_vms":                           c.newServer("basic_vms"),
		"GET " + p + "basic_vms":                            c.list("basic_vms"),
		"DELETE " + p + "basic_vms/{id}":                    c.dropServer("basic_vms"),
		"GET " + p + "instances/flavors":                    c.flavors("instances"),
		"GET " + p + "basic_vms/flavors":                    c.flavors("basic_vms"),
		"GET " + p + "pricing/instances/flavors":            c.prices("instances"),
		"GET " + p + "pricing/basic_vms/flavors":            c.prices("basic_vms"),
		"POST " + p + "pricing/instances":                   c.preview("instances"),
		"POST " + p + "pricing/basic_vms":                   c.preview("basic_vms"),
	} {
		c.mux.HandleFunc(at, f)
	}
	c.mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) { c.no(w, 404, "not-found", "", "No such URL.") })
	return c
}

func (c *gcoreCopy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, t := range c.tasks {
		switch t.state {
		case "NEW":
			if t.wait--; t.wait >= 0 {
				continue
			}
			t.state = "RUNNING"
			t.begin()
		case "RUNNING":
			if t.state = "FINISHED"; t.fail != "" {
				t.state = "ERROR"
				continue
			}
			t.end()
		}
	}
	switch r.Header.Get("Authorization") {
	case "APIKey 1234_good":
	case "APIKey 1234_observer":
		if r.Method != "GET" {
			c.no(w, 403, "permission-denied", "", "The credentials do not permit the operation.")
			return
		}
	default:
		c.no(w, 401, "unauthorized", "", "The request has no valid credentials.")
		return
	}
	c.mux.ServeHTTP(w, r)
}

func (c *gcoreCopy) orders(r *http.Request) bool {
	return r.Method == "POST" && (strings.HasSuffix(r.URL.Path, "/411/instances") || strings.HasSuffix(r.URL.Path, "/411/basic_vms")) && !strings.Contains(r.URL.Path, "pricing")
}

func (c *gcoreCopy) costs() (out []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, x := range c.things {
		if x.kind != "ssh_keys" && x.kind != "security_groups" {
			out = append(out, x.kind+" "+x.id)
		}
	}
	return out
}

func (c *gcoreCopy) free() (out []string) {
	for _, x := range c.things {
		if x.kind == "ssh_keys" || x.kind == "security_groups" {
			out = append(out, x.kind+" "+x.name)
		}
	}
	return out
}

func (c *gcoreCopy) no(w http.ResponseWriter, status int, code, reason, detail string) {
	body := gcoreObject{"type": code, "title": "A fixed sentence.", "status": status, "detail": detail, "hint": "Do something else.", "request_id": "r1", "trace_id": nil}
	if reason != "" {
		body["context"] = gcoreObject{"reason": reason, "region_id": 76, "resource_type": "instances", "resource_id": nil}
	}
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func (c *gcoreCopy) yes(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

// read takes a body apart the way the real one does: unknown and missing fields are refused.
func (c *gcoreCopy) read(w http.ResponseWriter, r *http.Request, must, may string) gcoreObject {
	var in gcoreObject
	if r.Header.Get("Content-Type") != "application/json" || json.NewDecoder(r.Body).Decode(&in) != nil {
		c.no(w, 400, "validation-error", "", "No JSON.")
		return nil
	}
	for k := range in {
		if !slices.Contains(strings.Fields(must+" "+may), k) {
			c.no(w, 400, "validation-error", "", "Extra inputs are not permitted: "+k)
			return nil
		}
	}
	for _, k := range strings.Fields(must) {
		if in[k] == nil {
			c.no(w, 400, "validation-error", "", "Field required: "+k)
			return nil
		}
	}
	return in
}

func (c *gcoreCopy) page(w http.ResponseWriter, r *http.Request, all []any, filters ...string) {
	q := r.URL.Query()
	for k := range q {
		if !slices.Contains(append(filters, "limit", "offset"), k) {
			c.no(w, 400, "validation-error", "", "Unknown query parameter "+k)
			return
		}
	}
	limit, offset := 10, 0
	if s := q.Get("limit"); s != "" {
		limit, _ = strconv.Atoi(s)
	}
	if s := q.Get("offset"); s != "" {
		offset, _ = strconv.Atoi(s)
	}
	if limit < 1 || limit > 1000 || offset < 0 {
		c.no(w, 400, "validation-error", "", "limit")
		return
	}
	if c.most > 0 {
		limit = min(limit, c.most)
	}
	part := all[min(offset, len(all)):min(offset+limit, len(all))]
	c.yes(w, gcoreObject{"count": len(all), "results": append([]any{}, part...)})
}

func (c *gcoreCopy) regions(w http.ResponseWriter, r *http.Request) {
	one := func(id int, name, country, state string, vm, basic bool, volumes ...string) any {
		o := gcoreObject{"id": id, "display_name": name, "country": country, "state": state, "access_level": "core", "has_kvm": vm, "has_basic_vm": basic, "available_volume_types": nil}
		if r.URL.Query().Get("show_volume_types") == "true" {
			o["available_volume_types"] = volumes
		}
		return o
	}
	c.page(w, r, []any{
		one(76, "Luxembourg-2", "LU", "ACTIVE", true, !c.noBasic, "standard", "ssd_hiiops", "cold"),
		one(124, "Almaty", "KZ", "ACTIVE", true, false, "standard"),
		one(99, "Old Town", "DE", "DELETED", true, true, "standard"),
	}, "show_volume_types")
}

func (c *gcoreCopy) images(w http.ResponseWriter, r *http.Request) {
	one := func(id, name, distro, version, arch string, gpu any, metal bool) any {
		return gcoreObject{"id": id, "name": name, "os_distro": distro, "os_version": version, "os_type": "linux", "architecture": arch, "gpu_driver": gpu, "is_baremetal": metal, "status": "active", "min_disk": 5, "visibility": "public"}
	}
	c.page(w, r, []any{
		one("img-gpu", "ubuntu-24.04-x64-nvidia", "ubuntu", "24.04", "x86_64", "nvidia", false),
		one("img-metal", "ubuntu-24.04-bm", "ubuntu", "24.04", "x86_64", nil, true),
		one("img-docker", "ubuntu-24.04-x64-docker", "ubuntu", "24.04", "x86_64", nil, false),
		one("img-24", "ubuntu-24.04-x64", "ubuntu", "24.04", "x86_64", nil, false),
		one("img-24-arm", "ubuntu-24.04-arm", "ubuntu", "24.04", "aarch64", nil, false),
		one("img-25", "ubuntu-25.10-x64", "ubuntu", "25.10", "x86_64", nil, false),
		one("img-d12", "debian-12-x64", "debian", "12", "x86_64", nil, false),
		one("img-rocky", "rocky-9-x64", "rocky", "9", "x86_64", nil, false),
	}, "visibility")
}

type gcoreModel struct {
	sort, name, arch, os string
	region, cores, ram   int
	disk                 int
	off                  bool
	month, hour          float64 // without tax
}

func (c *gcoreCopy) models() []gcoreModel {
	all := []gcoreModel{
		{sort: "instances", name: "g2-standard-2-4", arch: "x86_64", os: "linux", region: 76, cores: 2, ram: 4096, month: 30, hour: 0.04},
		{sort: "instances", name: "g2-standard-2-4", arch: "x86_64", os: "linux", region: 124, cores: 2, ram: 4096, month: 40, hour: 0.05},
		{sort: "instances", name: "g2-standard-1-2", arch: "x86_64", os: "linux", region: 76, cores: 1, ram: 2048, month: 15, hour: 0.02},
		{sort: "instances", name: "a1-standard-8-16", arch: "aarch64", os: "linux", region: 76, cores: 8, ram: 16384, month: 100, hour: 0.13},
		{sort: "instances", name: "g2w-standard-1-2", arch: "x86_64", os: "windows", region: 76, cores: 1, ram: 2048, month: 5, hour: 0.006},
		{sort: "instances", name: "g0-standard-1-2", arch: "x86_64", os: "linux", region: 76, cores: 1, ram: 2048, month: 4, hour: 0.005},
		{sort: "instances", name: "g2-memory-1-8", arch: "x86_64", os: "linux", region: 76, cores: 1, ram: 8192, month: 4, hour: 0.005},
		{sort: "instances", name: "g3a-standard-1-2", arch: "x86_64", os: "linux", region: 76, cores: 1, ram: 2048, off: true, month: 4, hour: 0.005},
	}
	if !c.noBasic {
		all = append(all,
			gcoreModel{sort: "basic_vms", name: "g2s-shared-1-1-25", arch: "x86_64", os: "linux", region: 76, cores: 1, ram: 1024, disk: 25, month: 4, hour: 0.0055},
			gcoreModel{sort: "basic_vms", name: "g1s-shared-1-0.5", arch: "x86_64", os: "linux", region: 76, cores: 1, ram: 512, disk: 20, month: 2, hour: 0.0027})
	}
	return all
}

func (c *gcoreCopy) flavors(sort string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		var out []any
		for _, m := range c.models() {
			free := !m.off && !c.gone
			if m.sort != sort || q.Has("available") && q.Get("available") != strconv.FormatBool(free) || q.Has("name[exact]") && !strings.EqualFold(q.Get("name[exact]"), m.name) ||
				q.Has("region_ids") && !slices.Contains(q["region_ids"], strconv.Itoa(m.region)) {
				continue
			}
			o := gcoreObject{"name": m.name, "architecture": m.arch, "os_type": m.os, "region_id": m.region, "vcpus": m.cores, "ram_mib": m.ram, "available": free}
			if sort == "basic_vms" {
				o["disk_gib"] = m.disk
			}
			out = append(out, o)
		}
		c.page(w, r, out, "available", "name[exact]", "region_ids")
	}
}

const gcoreTax = 1.2

func gcoreLine(month, hour float64) gcoreObject {
	return gcoreObject{"monthly": month * gcoreTax, "hourly": hour * gcoreTax, "monthly_before_discount": month * gcoreTax, "discount_percent": 0}
}

func (c *gcoreCopy) prices(sort string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var out []any
		for _, m := range c.models() {
			if m.sort != sort {
				continue
			}
			o := gcoreLine(m.month, m.hour)
			if c.net {
				o = gcoreObject{"monthly": m.month, "hourly": m.hour, "monthly_before_discount": m.month, "discount_percent": 0}
			}
			o["flavor_name"], o["region_id"], o["currency"] = m.name, m.region, "EUR"
			out = append(out, o)
		}
		c.page(w, r, out, "flavor_names", "region_ids")
	}
}

// preview: an address is 2 for a month and 0.003 for an hour, a gibibyte of the fast disk 0.1 and of the standard one
// 0.05, all before tax.
func (c *gcoreCopy) preview(sort string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		may := "interfaces"
		if sort == "instances" {
			may += " boot_volume data_volumes boot_volume_id data_volume_ids"
		}
		in := c.read(w, r, "region_id flavor_name", may)
		if in == nil {
			return
		}
		n := slices.IndexFunc(c.models(), func(m gcoreModel) bool {
			return m.sort == sort && m.name == in["flavor_name"] && float64(m.region) == in["region_id"]
		})
		if n < 0 {
			c.no(w, 400, "validation-error", "", "No such flavor.")
			return
		}
		m := c.models()[n]
		flavor := gcoreLine(m.month, m.hour)
		flavor["name"], flavor["count"] = m.name, 1
		ports, _ := in["interfaces"].([]any)
		ips := gcoreLine(2*float64(len(ports)), 0.003*float64(len(ports)))
		ips["count"] = len(ports)
		disks := []any{}
		given, _ := in["data_volumes"].([]any)
		for _, d := range given {
			d := d.(gcoreObject)
			size, each := d["size"].(float64), map[any]float64{"ssd_hiiops": 0.1, "standard": 0.05}[d["type"]]
			if each == 0 {
				c.no(w, 400, "validation-error", "", "No such volume type.")
				return
			}
			line := gcoreLine(size*each, size*each/730)
			line["size"], line["type"] = size, d["type"]
			disks = append(disks, line)
		}
		c.yes(w, gcoreObject{"currency": "EUR", "tax_percent": 20, "flavor": flavor, "external_ips": ips, "data_volumes": disks, "boot_volume": nil, "egress_traffic": nil})
	}
}

func (c *gcoreCopy) task(w http.ResponseWriter, r *http.Request) {
	for _, t := range c.tasks {
		if t.id != r.PathValue("id") {
			continue
		}
		o := gcoreObject{"id": t.id, "state": t.state, "task_type": "create_vm", "created_on": "2026-12-25T10:00:00", "user_id": 1, "error": nil, "created_resources": nil}
		if t.state == "FINISHED" {
			o["created_resources"] = t.made
		}
		if t.state == "ERROR" {
			o["error"] = t.fail
		}
		c.yes(w, o)
		return
	}
	c.no(w, 404, "not-found", "", "No such task.")
}

func (c *gcoreCopy) working(w http.ResponseWriter, r *http.Request) {
	var out []any
	for _, t := range c.tasks {
		if slices.Contains(r.URL.Query()["state"], t.state) {
			out = append(out, gcoreObject{"id": t.id, "state": t.state, "task_type": t.kind})
		}
	}
	c.page(w, r, out, "state", "project_id", "region_id")
}

func (c *gcoreCopy) id(kind string) string { c.last++; return fmt.Sprintf("%s-%d", kind, c.last) }

// work begins a task. begin happens with the next request, end with the one after that.
func (c *gcoreCopy) work(w http.ResponseWriter, t *gcoreTask) {
	t.id, t.state, t.wait = c.id("task"), "NEW", c.slow
	if t.begin == nil {
		t.begin = func() {}
	}
	if t.end == nil {
		t.end = func() {}
	}
	c.tasks = append(c.tasks, t)
	c.yes(w, gcoreObject{"tasks": []string{t.id}})
}

func (c *gcoreCopy) refused(w http.ResponseWriter, kind string) bool {
	what, why, _ := strings.Cut(c.refuse, " ")
	if what != kind {
		return false
	}
	code, reason, _ := strings.Cut(why, ":")
	c.no(w, 400, code, reason, "It is not possible.")
	return true
}

func gcoreTags(v any) map[string]string {
	out := map[string]string{}
	all, _ := v.(gcoreObject)
	for k, v := range all {
		out[k], _ = v.(string)
	}
	return out
}

func (c *gcoreCopy) build(w http.ResponseWriter, kind string, region int, in gcoreObject, ready string) {
	name, _ := in["name"].(string)
	x := &gcoreThing{kind: kind, id: c.id(kind), name: name, status: "creating", region: region, tags: gcoreTags(in["tags"]), body: in}
	c.work(w, &gcoreTask{kind: "create_" + strings.TrimSuffix(kind, "s"), made: map[string][]string{kind: {x.id}}, begin: func() { c.things = append(c.things, x) }, end: func() { x.status = ready }})
}

func (c *gcoreCopy) newKey(w http.ResponseWriter, r *http.Request) {
	in := c.read(w, r, "name", "public_key shared_in_project")
	if in == nil {
		return
	}
	x := &gcoreThing{kind: "ssh_keys", id: c.id("key"), name: in["name"].(string), status: "ACTIVE", body: in}
	c.things = append(c.things, x)
	w.WriteHeader(201)
	c.yes(w, gcoreObject{"id": x.id, "name": x.name, "public_key": in["public_key"], "private_key": nil, "state": "ACTIVE"})
}

func (c *gcoreCopy) newGroup(w http.ResponseWriter, r *http.Request) {
	region, _ := strconv.Atoi(r.PathValue("region"))
	if in := c.read(w, r, "name", "description rules tags"); in != nil && !c.refused(w, "security_groups") {
		c.build(w, "security_groups", region, in, "")
	}
}

func (c *gcoreCopy) newVolume(w http.ResponseWriter, r *http.Request) {
	in := c.read(w, r, "name source size image_id", "type_name tags attachment_tag instance_id_to_attach_to lifecycle_policy_ids")
	region, _ := strconv.Atoi(r.PathValue("region"))
	if in == nil || c.refused(w, "volumes") {
		return
	}
	if in["source"] != "image" || region == 124 && in["type_name"] != "standard" {
		c.no(w, 400, "validation-error", "", "source or type_name")
		return
	}
	c.build(w, "volumes", region, in, "available")
}

func (c *gcoreCopy) newPort(w http.ResponseWriter, r *http.Request) {
	in := c.read(w, r, "region_id", "allowed_address_pairs ip_assignments network_id port_security_enabled security_group_ids tags")
	if in == nil || c.refused(w, "ports") {
		return
	}
	if in["port_security_enabled"] != nil && in["network_id"] == nil {
		c.no(w, 400, "validation-error", "", "A port in the region's public network refuses port_security_enabled.")
		return
	}
	if r.URL.Query().Get("dry_run") == "true" {
		c.yes(w, gcoreObject{"tasks": []string{}})
		return
	}
	groups, _ := in["security_group_ids"].([]any)
	for _, g := range groups {
		if c.one("security_groups", g.(string)) == nil {
			c.no(w, 400, "validation-error", "", "No such security group.")
			return
		}
	}
	c.build(w, "ports", int(in["region_id"].(float64)), in, "")
}

func (c *gcoreCopy) one(kind string, id any) *gcoreThing {
	for _, x := range c.things {
		if x.kind == kind && x.id == id {
			return x
		}
	}
	return nil
}

func (c *gcoreCopy) newServer(kind string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		must := "region_id flavor_name interfaces image_id"
		if kind == "instances" {
			must = "region_id flavor_name interfaces boot_volume_id"
		}
		in := c.read(w, r, must, "name password ssh_key_id tags user_data")
		if in == nil || c.refused(w, "servers") {
			return
		}
		if script, err := base64.StdEncoding.DecodeString(in["user_data"].(string)); err != nil || len(script) > 65535 {
			c.no(w, 400, "validation-error", "", "user_data has a maximum of 65535 bytes.")
			return
		}
		x := &gcoreThing{kind: kind, id: c.id("server"), name: in["name"].(string), region: int(in["region_id"].(float64)), status: "provisioning", tags: gcoreTags(in["tags"]), body: in}
		for _, i := range in["interfaces"].([]any) {
			x.parts = append(x.parts, i.(gcoreObject)["port_id"].(string))
		}
		if kind == "instances" {
			v := c.one("volumes", in["boot_volume_id"])
			if v == nil || v.status != "available" {
				c.no(w, 409, "resource-busy", "", "The volume is not available.")
				return
			}
			x.parts = append(x.parts, v.id)
		}
		for _, id := range x.parts {
			if part := c.one("ports", id); part == nil && c.one("volumes", id) == nil || part != nil && (part.on != "" || part.region != x.region) {
				c.no(w, 400, "validation-error", "", "No such port.")
				return
			}
		}
		t := &gcoreTask{kind: map[string]string{"instances": "create_vm", "basic_vms": "create_basic_vm"}[kind], fail: c.fail, made: map[string][]string{map[string]string{"instances": "instances", "basic_vms": "basic_vm"}[kind]: {x.id}}}
		t.begin = func() {
			c.things = append(c.things, x)
			for _, y := range c.things {
				if slices.Contains(x.parts, y.id) {
					if y.on = x.id; y.kind == "volumes" {
						y.status = "in-use"
					}
				}
			}
		}
		if t.end = func() { x.status = "active" }; c.fail != "" {
			x.status = "error"
		}
		c.work(w, t)
	}
}

func (c *gcoreCopy) list(kind string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		var out []any
		for _, x := range c.things {
			if x.kind != kind || r.PathValue("region") != "" && r.PathValue("region") != strconv.Itoa(x.region) || q.Has("region_ids") && !slices.Contains(q["region_ids"], strconv.Itoa(x.region)) {
				continue
			}
			if tag := q["tags[gocker]"]; tag != nil && !slices.Contains(tag, x.tags["gocker"]) {
				continue
			}
			if _, has := x.tags[q.Get("tag_key")]; q.Has("tag_key") && !has {
				continue
			}
			o := gcoreObject{"id": x.id, "name": x.name, "region_id": x.region, "status": x.status, "tags": x.tags}
			pairs := []any{}
			for k, v := range x.tags {
				pairs = append(pairs, gcoreObject{"key": k, "value": v, "read_only": false})
			}
			switch kind {
			case "ssh_keys": // the name may be a part of it here
				if !strings.Contains(x.name, q.Get("name")) {
					continue
				}
				o = gcoreObject{"id": x.id, "name": x.name, "public_key": x.body["public_key"], "state": x.status}
			case "security_groups":
				if q.Has("name") && q.Get("name") != x.name {
					continue
				}
				delete(o, "tags")
				o["tags_v2"] = pairs
			case "volumes":
				o["tags"] = pairs
			case "ports":
				if o["attached_to"] = nil; x.on != "" {
					o["attached_to"] = gcoreObject{"resource_id": x.on, "resource_type": "instance", "trunk": nil}
				}
			default:
				ips := []any{gcoreObject{"ip_address": "2a03:90c0::5", "subnet_id": "s6"}, gcoreObject{"ip_address": "192.168.123.20", "subnet_id": "s1"}, gcoreObject{"ip_address": "203.0.113.42", "subnet_id": "s4"}}
				o["interfaces"] = []any{gcoreObject{"port_id": x.parts[0], "ip_assignments": ips}}
			}
			out = append(out, o)
		}
		filters := map[string][]string{"ssh_keys": {"name"}, "security_groups": {"name"}, "volumes": {"tag_key"}}[kind]
		if filters == nil {
			filters = []string{"tags[gocker]", "region_ids"}
		}
		c.page(w, r, out, filters...)
	}
}

func (c *gcoreCopy) lose(ids ...string) {
	c.things = slices.DeleteFunc(c.things, func(x *gcoreThing) bool { return slices.Contains(ids, x.id) })
}

func (c *gcoreCopy) drop(kind string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		x := c.one(kind, r.PathValue("id"))
		switch {
		case x == nil:
			c.no(w, 404, "not-found", "", "No such thing.")
		case x.on != "" || kind == "volumes" && x.status != "available":
			c.no(w, 400, "resource-in-use", "", "A server uses it.")
		case kind == "security_groups" && slices.ContainsFunc(c.things, func(p *gcoreThing) bool {
			return p.kind == "ports" && strings.Contains(fmt.Sprint(p.body["security_group_ids"]), x.id)
		}):
			c.no(w, 400, "resource-in-use", "", "A port uses it.")
		case kind == "security_groups" || kind == "ssh_keys":
			c.lose(x.id)
			w.WriteHeader(204)
		default:
			c.work(w, &gcoreTask{end: func() { c.lose(x.id) }})
		}
	}
}

// dropServer keeps the ports and volumes unless it is told otherwise.
func (c *gcoreCopy) dropServer(kind string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		x, q := c.one(kind, r.PathValue("id")), r.URL.Query()
		if x == nil {
			c.no(w, 404, "not-found", "", "No such server.")
			return
		}
		if kind == "basic_vms" && q.Has("all_volumes") {
			c.no(w, 400, "validation-error", "", "all_volumes")
			return
		}
		c.work(w, &gcoreTask{begin: func() { x.status = "deleting" }, end: func() { c.end(x, q) }})
	}
}

func (c *gcoreCopy) end(x *gcoreThing, q url.Values) {
	gone := []string{x.id}
	for _, y := range c.things {
		if y.on != x.id {
			continue
		}
		if y.on = ""; q.Get("all_"+y.kind) == "true" {
			gone = append(gone, y.id)
		} else if y.kind == "volumes" {
			y.status = "available"
		}
	}
	c.lose(gone...)
}

func (c *gcoreCopy) server() *gcoreThing {
	for _, x := range c.things {
		if x.kind == "instances" || x.kind == "basic_vms" {
			return x
		}
	}
	return nil
}

func (c *gcoreCopy) got(t *testing.T, w wish) {
	c.mu.Lock()
	defer c.mu.Unlock()
	x := c.server()
	if x == nil {
		t.Fatal("no server")
	}
	script, err := base64.StdEncoding.DecodeString(x.body["user_data"].(string))
	if err != nil || string(script) != w.Script {
		t.Errorf("script %q %v", script, err)
	}
	if k := c.one("ssh_keys", x.body["ssh_key_id"]); k == nil || k.body["public_key"] != w.Key {
		t.Errorf("key %+v", k)
	}
	if x.name != w.Name || x.tags["gocker"] != w.Mark || strconv.Itoa(x.region) != w.Place || x.kind+"/"+x.body["flavor_name"].(string) != w.Size {
		t.Errorf("server %+v", x)
	}
	image := x.body["image_id"]
	if x.kind == "instances" {
		v := c.one("volumes", x.body["boot_volume_id"])
		image = v.body["image_id"]
		if v.tags["gocker"] != w.Mark || v.body["size"] != 25.0 && v.body["size"] != 50.0 && v.body["size"] != 100.0 {
			t.Errorf("volume %+v", v)
		}
	}
	if image != "img-24" {
		t.Errorf("image %v", image)
	}
	port := c.one("ports", x.parts[0])
	groups, _ := port.body["security_group_ids"].([]any)
	if len(groups) != 1 || port.tags["gocker"] != w.Mark {
		t.Fatalf("port %+v", port)
	}
	open := map[string]int{}
	for _, rule := range c.one("security_groups", groups[0]).body["rules"].([]any) {
		rule := rule.(gcoreObject)
		if rule["remote_ip_prefix"] != "0.0.0.0/0" || rule["ethertype"] != "IPv4" {
			t.Errorf("rule %v", rule)
		}
		open[fmt.Sprint(rule["direction"], " ", rule["protocol"], " ", rule["port_range_min"], "-", rule["port_range_max"])]++
	}
	if want := (map[string]int{"egress <nil> <nil>-<nil>": 1, "ingress tcp 22-22": 1, "ingress tcp 80-80": 1, "ingress tcp 443-443": 1}); fmt.Sprint(open) != fmt.Sprint(want) {
		t.Errorf("open: %v", open)
	}
}

func gcoreTrial(set func(*gcoreCopy)) trial {
	return trial{
		kind: gcoreKind,
		good: key{"token": "1234_good", "project": "411"}, wrong: key{"token": "1234_stolen", "project": "411"},
		serve: func(t *testing.T) replica {
			c := newGcoreCopy(t)
			if set != nil {
				set(c)
			}
			return c
		},
	}
}

func TestGcore(t *testing.T)          { gcoreTrial(nil).run(t) }
func TestGcoreInstances(t *testing.T) { gcoreTrial(func(c *gcoreCopy) { c.noBasic = true }).run(t) }
func TestGcorePages(t *testing.T) {
	gcoreTrial(func(c *gcoreCopy) { c.noBasic, c.most = true, 1 }).run(t)
}

func gcoreCode(err error) string {
	var told *core.Error
	if errors.As(err, &told) {
		return told.Code
	}
	return fmt.Sprint(err)
}

func TestGcorePrices(t *testing.T) {
	for _, net := range []bool{false, true} {
		x := gcoreTrial(func(c *gcoreCopy) { c.net = net })
		c, _ := x.open(t, x.good, nil)
		o, err := c.offers(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		o.tidy()
		got := map[string]string{}
		for _, s := range o.Sizes {
			for at, p := range s.Prices {
				got[at+" "+s.ID] = fmt.Sprintf("%s %s %d GiB, %d MiB, %s %v", p.Month, p.Hour, s.Disk>>30, s.Memory>>20, s.Arch, s.Own)
			}
		}
		// Server, address and disk, and 20 percent tax on all of them.
		want := map[string]string{
			"76 basic_vms/g2s-shared-1-1-25": "7.20 0.0102 25 GiB, 1024 MiB, amd64 false",      // (4+2)*1.2
			"76 instances/g2-standard-1-2":   "23.40 0.03171 25 GiB, 2048 MiB, amd64 true",     // (15+2+2.5)*1.2
			"76 instances/g2-standard-2-4":   "44.40 0.059819 50 GiB, 4096 MiB, amd64 true",    // (30+2+5)*1.2
			"124 instances/g2-standard-2-4":  "53.40 0.06771 50 GiB, 4096 MiB, amd64 true",     // (40+2+2.5)*1.2
			"76 instances/a1-standard-8-16":  "134.40 0.176038 100 GiB, 16384 MiB, arm64 true", // (100+2+10)*1.2
		}
		for id := range want {
			if got[id] != want[id] {
				t.Errorf("net %v, %s: %q, want %q", net, id, got[id], want[id])
			}
		}
		if len(got) != len(want) || o.Currency != "EUR" || len(o.Systems) != 2 || len(o.Places) != 2 {
			t.Errorf("%v %+v %+v", got, o.Systems, o.Places)
		}
	}
}

func TestGcoreRefusals(t *testing.T) {
	for name, x := range map[string]struct {
		set  func(*gcoreCopy)
		want string
	}{
		"gone":     {func(c *gcoreCopy) { c.gone = true }, "sold_out"},
		"room":     {func(c *gcoreCopy) { c.refuse = "servers not-available:capacity" }, "sold_out"},
		"later":    {func(c *gcoreCopy) { c.fail = "No valid host was found. There are not enough hosts available." }, "sold_out"},
		"broken":   {func(c *gcoreCopy) { c.fail = "Something else." }, "company_refused"},
		"limit":    {func(c *gcoreCopy) { c.refuse = "volumes quota-exceeded" }, "account_limit"},
		"limit ip": {func(c *gcoreCopy) { c.refuse = "ports quota-exceeded" }, "account_limit"},
		"money":    {func(c *gcoreCopy) { c.refuse = "servers not-available:balance" }, "account_payment"},
	} {
		t.Run(name, func(t *testing.T) {
			tr := gcoreTrial(func(c *gcoreCopy) { c.noBasic = true })
			c, r := tr.open(t, tr.good, nil)
			w := tr.wish(t, c)
			x.set(r.(*gcoreCopy))
			if m, err := c.create(t.Context(), w); gcoreCode(err) != x.want {
				t.Errorf("%+v %v, want %s", m, err, x.want)
			}
			if left := append(r.costs(), r.(*gcoreCopy).free()...); len(left) > 0 {
				t.Errorf("left behind: %v", left)
			}
		})
	}
}

// TestGcoreBreaksOff loses the answer to each thing create makes, once alone and once with the company away from then on.
func TestGcoreBreaksOff(t *testing.T) {
	for _, at := range []string{"/ssh_keys/", "/security_groups/", "/ports", "/volumes/", "/411/instances"} {
		for _, away := range []bool{false, true} {
			t.Run(fmt.Sprint(strings.Trim(at, "/"), away), func(t *testing.T) {
				var mu sync.Mutex
				armed, dead := false, false
				tr := gcoreTrial(func(c *gcoreCopy) { c.noBasic = true })
				c, r := tr.open(t, tr.good, func(next http.Handler) http.Handler {
					return http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
						mu.Lock()
						hit, off := armed && q.Method == "POST" && (strings.Contains(q.URL.Path, at) && at[len(at)-1] == '/' || strings.HasSuffix(q.URL.Path, at)), dead
						if hit {
							armed, dead = false, away
						}
						mu.Unlock()
						switch {
						case off:
							http.Error(w, "away", 503)
						case hit:
							next.ServeHTTP(httptest.NewRecorder(), q)
							panic(http.ErrAbortHandler)
						default:
							next.ServeHTTP(w, q)
						}
					})
				})
				w := tr.wish(t, c)
				mu.Lock()
				armed = true
				mu.Unlock()
				if m, err := c.create(t.Context(), w); gcoreCode(err) != "company_away" || m.ID != "" {
					t.Fatalf("%+v %v", m, err)
				}
				mu.Lock()
				if armed {
					t.Error("nothing was lost")
				}
				dead = false
				mu.Unlock()
				var found []machine
				for range 4 { // the work there goes on meanwhile
					var err error
					if found, err = c.find(t.Context(), w.Mark); err != nil {
						t.Fatal(err)
					}
				}
				if had := r.costs(); len(had) > 0 && len(found) != 1 {
					t.Fatalf("%v is forgotten: %+v", had, found)
				}
				for _, m := range found {
					if err := c.remove(t.Context(), m.ID); err != nil {
						t.Fatal(err)
					}
				}
				if left := r.costs(); len(left) > 0 {
					t.Errorf("still costs money: %v", left)
				}
			})
		}
	}
}

// The company accepted the order and shows nothing of it yet. A server that appears after we said it is gone would be
// paid for ever.
func TestGcoreRemoveEarly(t *testing.T) {
	for _, at := range []string{"/ports", "/volumes/411/76", "/411/basic_vms", "/411/instances"} {
		tr := gcoreTrial(func(c *gcoreCopy) { c.noBasic = at != "/411/basic_vms" })
		var armed atomic.Bool
		c, r := tr.open(t, tr.good, func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
				if q.Method == "POST" && strings.HasSuffix(q.URL.Path, at) && armed.CompareAndSwap(true, false) {
					next.(*gcoreCopy).slow = 40
					next.ServeHTTP(httptest.NewRecorder(), q)
					panic(http.ErrAbortHandler)
				}
				next.ServeHTTP(w, q)
			})
		})
		w := tr.wish(t, c)
		if at == "/volumes/411/76" {
			w.Place = "76"
		}
		armed.Store(true)
		if _, err := c.create(t.Context(), w); gcoreCode(err) != "company_away" || armed.Load() {
			t.Fatalf("%s: %v", at, err)
		}
		if err := c.remove(t.Context(), w.Place+"/"+w.Mark); err != nil {
			t.Fatal(err)
		}
		for range 100 { // whatever is still under way there comes to its end
			_, _ = c.look(t.Context(), "76/x")
		}
		if left := r.costs(); len(left) > 0 {
			t.Errorf("%s: appeared after remove: %v", at, left)
		}
	}
}

// The panel stops after each single thing remove deletes, and is asked again.
func TestGcoreRemoveBreaksOff(t *testing.T) {
	for n := 1; ; n++ {
		tr := gcoreTrial(func(c *gcoreCopy) { c.noBasic = true })
		var count atomic.Int32
		var dead atomic.Bool
		c, r := tr.open(t, tr.good, func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
				if dead.Load() {
					http.Error(w, "away", 503)
					return
				}
				next.ServeHTTP(w, q)
				dead.Store(q.Method == "DELETE" && int(count.Add(1)) == n)
			})
		})
		w := tr.wish(t, c)
		m, err := c.create(t.Context(), w)
		if err != nil {
			t.Fatal(err)
		}
		err = c.remove(t.Context(), m.ID)
		if !dead.Swap(false) {
			if n != 6 || err != nil { // server, disk, address, rules and key
				t.Errorf("remove deleted %d things: %v", n-1, err)
			}
			return
		}
		if had := r.costs(); err == nil && len(had) > 0 {
			t.Errorf("after %d: it says gone and leaves %v", n, had)
		}
		if found, err := c.find(t.Context(), w.Mark); err != nil || len(r.costs()) > 0 && len(found) != 1 {
			t.Errorf("after %d: %v is forgotten: %+v %v", n, r.costs(), found, err)
		}
		if err := c.remove(t.Context(), m.ID); err != nil || len(r.costs())+len(r.(*gcoreCopy).free()) > 0 {
			t.Errorf("after %d: %v, left %v %v", n, err, r.costs(), r.(*gcoreCopy).free())
		}
	}
}

// Somebody deletes the server there by hand. Its disk and address stay and cost money.
func TestGcoreDeletedByHand(t *testing.T) {
	tr := gcoreTrial(func(c *gcoreCopy) { c.noBasic = true })
	c, r := tr.open(t, tr.good, nil)
	w := tr.wish(t, c)
	m, err := c.create(t.Context(), w)
	if err != nil {
		t.Fatal(err)
	}
	g := r.(*gcoreCopy)
	g.end(g.server(), nil)
	if len(r.costs()) != 2 {
		t.Fatalf("%v", r.costs())
	}
	if _, err := c.look(t.Context(), m.ID); !errors.Is(err, errGone) {
		t.Errorf("look: %v", err)
	}
	if all, err := c.find(t.Context(), w.Mark); err != nil || len(all) != 1 || all[0].ID != m.ID {
		t.Errorf("find: %+v %v", all, err)
	}
	if err := c.remove(t.Context(), m.ID); err != nil || len(r.costs())+len(g.free()) > 0 {
		t.Errorf("%v, left %v %v", err, r.costs(), g.free())
	}
}

// Two servers share the key, and removing one leaves the other alone.
func TestGcoreTwo(t *testing.T) {
	tr := gcoreTrial(nil)
	c, r := tr.open(t, tr.good, nil)
	one := tr.wish(t, c)
	two := one
	two.Mark, two.Name = "gocker-another-one", "b"
	a, err := c.create(t.Context(), one)
	if err != nil {
		t.Fatal(err)
	}
	b, err := c.create(t.Context(), two)
	if err != nil {
		t.Fatal(err)
	}
	if free := r.(*gcoreCopy).free(); len(free) != 3 {
		t.Errorf("one key and two groups: %v", free)
	}
	if err := c.remove(t.Context(), a.ID); err != nil {
		t.Fatal(err)
	}
	if m, err := c.look(t.Context(), b.ID); err != nil || !m.Running || m.Address != "203.0.113.42" || len(r.costs()) != 2 {
		t.Errorf("%+v %v %v", m, err, r.costs())
	}
}

func TestGcoreKeys(t *testing.T) {
	tr := gcoreTrial(nil)
	c, _ := tr.open(t, key{"token": "1234_observer", "project": "411"}, nil)
	if err := c.check(t.Context()); gcoreCode(err) != "key_rights" {
		t.Errorf("a role that only reads: %v", err)
	}
	full := gcoreTrial(func(c *gcoreCopy) { c.refuse = "ports quota-exceeded" })
	if c, _ = full.open(t, full.good, nil); c.check(t.Context()) != nil {
		t.Error("a full limit is no fault of the key")
	}
	if _, err := gcoreKind.open(key{"token": "x", "project": "../1"}, "", nil); gcoreCode(err) != "bad_project" {
		t.Errorf("project: %v", err)
	}
}

// A disk and an address that somebody attached there by hand carry no mark. They may hold what nobody wants to lose, so
// they stay in the account.
func TestGcoreAddedByHand(t *testing.T) {
	for _, noBasic := range []bool{false, true} {
		tr := gcoreTrial(func(c *gcoreCopy) { c.noBasic = noBasic })
		c, r := tr.open(t, tr.good, nil)
		m, err := c.create(t.Context(), tr.wish(t, c))
		if err != nil {
			t.Fatal(err)
		}
		g := r.(*gcoreCopy)
		var theirs []string
		for _, kind := range []string{"volumes", "ports"} {
			x := &gcoreThing{kind: kind, id: g.id(kind), status: "in-use", region: 76, on: g.server().id}
			g.things, theirs = append(g.things, x), append(theirs, kind+" "+x.id)
		}
		if err := c.remove(t.Context(), m.ID); err != nil || !slices.Equal(r.costs(), theirs) {
			t.Errorf("%v, left %v, want %v", err, r.costs(), theirs)
		}
	}
}

// A script that is too long is refused by the company, and nothing stays behind.
func TestGcoreLongScript(t *testing.T) {
	tr := gcoreTrial(nil)
	c, r := tr.open(t, tr.good, nil)
	w := tr.wish(t, c)
	w.Script = "#!/bin/sh\n" + strings.Repeat("# ü\n", 20000)
	if m, err := c.create(t.Context(), w); gcoreCode(err) != "company_refused" || len(r.costs()) > 0 {
		t.Errorf("%+v %v, left %v", m, err, r.costs())
	}
	w.Script = w.Script[:65535]
	if _, err := c.create(t.Context(), w); err != nil {
		t.Error(err)
	}
	r.got(t, w)
}

// A disk that lost both its server and its address is found all the same.
func TestGcoreLonelyDisk(t *testing.T) {
	tr := gcoreTrial(func(c *gcoreCopy) { c.noBasic = true })
	c, r := tr.open(t, tr.good, nil)
	w := tr.wish(t, c)
	m, err := c.create(t.Context(), w)
	if err != nil {
		t.Fatal(err)
	}
	g := r.(*gcoreCopy)
	g.end(g.server(), url.Values{"all_ports": {"true"}})
	if all, err := c.find(t.Context(), w.Mark); err != nil || len(all) != 1 || all[0].ID != m.ID {
		t.Errorf("%+v %v, but %v", all, err, r.costs())
	}
}
